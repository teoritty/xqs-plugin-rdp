package proxy

import "encoding/binary"

// A patch of one field in the browser's first message after the cutoff point.
//
// This is the only place where the plugin parses bytes AFTER the handshake,
// and the exception here is forced, not convenient. The two sides demand
// incompatible things, and both legitimately:
//
//   - The client (ironrdp-web with enableCredssp(false)) advertises only SSL
//     and rejects a response naming a protocol it did not request: "client
//     advertised SSL, but server selected HYBRID" —
//     ironrdp-connector/src/lib.rs:409.
//   - Per MS-RDPBCGR 3.3.5.3.1 the server must drop the connection if
//     clientCoreData.serverSelectedProtocol does not match what it selected
//     in the RDP Negotiation Response.
//
// No single value can please both. So the browser is told SSL, and here what
// it was told is corrected to the truth on the way to the server. Both
// behaviours were reproduced on the live test rig, not derived from the
// documentation.

const (
	// csCoreType is TS_UD_CS_CORE, the GCC user data block type. In the
	// stream it is little-endian, i.e. the bytes 0x01 0xC0.
	csCoreTypeLo = 0x01
	csCoreTypeHi = 0xC0

	// csCoreSelectedOffset is the offset of serverSelectedProtocol from the
	// start of the block (MS-RDPBCGR 2.2.1.3.2: 4-byte header, then fixed
	// fields).
	csCoreSelectedOffset = 212

	// Block length bounds. The lower one — the field must fit in full; the
	// upper one rules out an accidental two-byte match in foreign data.
	csCoreMinLen = csCoreSelectedOffset + 4
	csCoreMaxLen = 512
)

// patchServerSelectedProtocol patches serverSelectedProtocol in CS_CORE.
//
// Returns whether the block was found. A missing block is not an error: the
// field is optional, and an old client is entitled not to send it. Then
// there is nothing to patch either, and the server has nothing to fault such
// a client with.
func patchServerSelectedProtocol(pdu []byte, selected uint32) bool {
	for i := 0; i+4 <= len(pdu); i++ {
		if pdu[i] != csCoreTypeLo || pdu[i+1] != csCoreTypeHi {
			continue
		}
		length := int(binary.LittleEndian.Uint16(pdu[i+2 : i+4]))
		if length < csCoreMinLen || length > csCoreMaxLen || i+length > len(pdu) {
			continue
		}
		binary.LittleEndian.PutUint32(pdu[i+csCoreSelectedOffset:i+csCoreSelectedOffset+4], selected)
		return true
	}
	return false
}
