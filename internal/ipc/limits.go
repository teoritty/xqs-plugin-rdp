package ipc

// Ceilings and frame kinds of the channel bus (docs/plugin-api.md, "Frame
// layer").
//
// Exceeding a ceiling is not backpressure and not a reason to retry: the core
// closes stdio and kills the process, then starts crash-recovery. So every
// check here is one-sided and strict.
const (
	// MaxJSONRPC is the control-plane ceiling, kind 0x01.
	MaxJSONRPC = 256 << 10
	// MaxChannelData is the general binary-channel ceiling, kind 0x02.
	MaxChannelData = 1 << 20
	// MaxEmbedStream is a separate, lower ceiling for the embed-stream
	// purpose. It is invisible at the frame level: the kind is the same, and
	// only whoever opened the channel knows the purpose. They must cut.
	//
	MaxEmbedStream = 64 << 10
	// creditPayloadLen: the credit frame is fixed: [4B channelId][4B credit].
	creditPayloadLen = 8
)

const (
	KindJSONRPC     byte = 0x01
	KindChannelData byte = 0x02
	KindCredit      byte = 0x03
)

// maxPayload returns the ceiling for a kind. The second value is false for
// anything unknown: 0x04-0x0F are reserved and forbidden in v1, while 0x00
// and everything else are not defined at all.
func maxPayload(kind byte) (int, bool) {
	switch kind {
	case KindJSONRPC:
		return MaxJSONRPC, true
	case KindChannelData:
		return MaxChannelData, true
	case KindCredit:
		return creditPayloadLen, true
	default:
		return 0, false
	}
}

// exactPayload reports whether kind must have exactly maxPayload bytes. For
// credit the length is fixed, and "less" is just as wrong as "more".
func exactPayload(kind byte) bool { return kind == KindCredit }
