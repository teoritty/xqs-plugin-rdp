package proxy

import (
	"bytes"
	"encoding/binary"
	"testing"

	"xqs-plugin-rdp/internal/cleanpath"
	"xqs-plugin-rdp/internal/x224"
)

// csCorePDU builds a packet arranged like a real MCS Connect Initial: a
// prefix, a CS_CORE block with a declared length, and a tail.
//
// The block size and field offset come from MS-RDPBCGR 2.2.1.3.2 — the same
// ones by which the field was found in a live ironrdp-web packet (383 bytes,
// block at offset 137).
func csCorePDU(prefixLen int, selected uint32) []byte {
	const blockLen = 216
	out := make([]byte, prefixLen)
	for i := range out {
		out[i] = 0xAA
	}
	block := make([]byte, blockLen)
	block[0], block[1] = csCoreTypeLo, csCoreTypeHi
	binary.LittleEndian.PutUint16(block[2:4], blockLen)
	binary.LittleEndian.PutUint32(block[csCoreSelectedOffset:csCoreSelectedOffset+4], selected)
	out = append(out, block...)
	return append(out, 0xBB, 0xBB)
}

// REGRESSION: the server gets the protocol it selected itself.
//
// We tell the browser SSL — otherwise the client rejects the response. Per
// MS-RDPBCGR 3.3.5.3.1 the server drops the connection when clientCoreData
// does not confirm its choice. Until the field was patched, this looked like
// endless "authenticating": it breaks after the cutoff point.
func TestPatchServerSelectedProtocolRewritesTheField(t *testing.T) {
	pdu := csCorePDU(137, x224.ProtocolSSL)

	if !patchServerSelectedProtocol(pdu, x224.ProtocolHybrid) {
		t.Fatal("блок CS_CORE не найден")
	}
	got := binary.LittleEndian.Uint32(pdu[137+csCoreSelectedOffset : 137+csCoreSelectedOffset+4])
	if got != x224.ProtocolHybrid {
		t.Fatalf("serverSelectedProtocol = %d, ожидался HYBRID", got)
	}
}

// Exactly four bytes are patched: everything else is client data, and we
// have neither the means nor the reason to touch it.
func TestPatchServerSelectedProtocolTouchesNothingElse(t *testing.T) {
	pdu := csCorePDU(137, x224.ProtocolSSL)
	before := append([]byte(nil), pdu...)

	patchServerSelectedProtocol(pdu, x224.ProtocolHybrid)

	at := 137 + csCoreSelectedOffset
	if !bytes.Equal(before[:at], pdu[:at]) {
		t.Fatal("байты до поля изменились")
	}
	if !bytes.Equal(before[at+4:], pdu[at+4:]) {
		t.Fatal("байты после поля изменились")
	}
}

// The field is optional. Its absence is no reason to tear down the
// connection: the server has nothing to fault such a client with.
func TestPatchServerSelectedProtocolReportsAMissingBlock(t *testing.T) {
	cases := map[string][]byte{
		"нет блока": bytes.Repeat([]byte{0xAA}, 300),
		"блок короче поля": func() []byte {
			b := make([]byte, 40)
			b[0], b[1] = csCoreTypeLo, csCoreTypeHi
			binary.LittleEndian.PutUint16(b[2:4], 40)
			return b
		}(),
		"длина за пределами пакета": func() []byte {
			b := make([]byte, 40)
			b[0], b[1] = csCoreTypeLo, csCoreTypeHi
			binary.LittleEndian.PutUint16(b[2:4], 300)
			return b
		}(),
	}
	for name, pdu := range cases {
		t.Run(name, func(t *testing.T) {
			if patchServerSelectedProtocol(pdu, x224.ProtocolHybrid) {
				t.Fatal("блок найден там, где его нет")
			}
		})
	}
}

// Exactly one packet is read: right after it comes the stream that the relay
// takes for itself, and one extra read byte would steal its beginning.
func TestForwardConnectInitialReadsExactlyOnePDU(t *testing.T) {
	pdu := csCorePDU(137, x224.ProtocolSSL)
	binary.BigEndian.PutUint16(pdu[2:4], uint16(len(pdu)))
	pdu[0] = 0x03
	trailing := []byte{0x11, 0x22, 0x33}

	browser := bytes.NewReader(append(append([]byte(nil), pdu...), trailing...))
	var server bytes.Buffer

	if err := forwardConnectInitial(browser, &server, x224.ProtocolHybrid); err != nil {
		t.Fatalf("forwardConnectInitial: %v", err)
	}
	if server.Len() != len(pdu) {
		t.Fatalf("серверу ушло %d байт, ожидалось %d", server.Len(), len(pdu))
	}
	sent := server.Bytes()
	got := binary.LittleEndian.Uint32(sent[137+csCoreSelectedOffset : 137+csCoreSelectedOffset+4])
	if got != x224.ProtocolHybrid {
		t.Fatalf("серверу ушёл протокол %d", got)
	}
	rest := make([]byte, 3)
	if _, err := browser.Read(rest); err != nil {
		t.Fatalf("хвост потока прочитан не полностью: %v", err)
	}
	if !bytes.Equal(rest, trailing) {
		t.Fatalf("из потока съедено лишнее: % x", rest)
	}
}

// The browser is told SSL — the only thing a client with CredSSP turned off
// will accept. Its own words: "client advertised SSL, but server selected
// HYBRID" (ironrdp-connector/src/lib.rs:409), verified on the live test rig.
func TestBrowserResponseTellsTheBrowserSSL(t *testing.T) {
	raw, err := browserResponse(serverLeg{
		chain:    [][]byte{{0x30, 0x82, 0x01}},
		selected: x224.ProtocolHybrid,
	}, "10.0.0.5:3389")
	if err != nil {
		t.Fatalf("browserResponse: %v", err)
	}
	got, err := cleanpath.ParseResponseForTest(raw)
	if err != nil {
		t.Fatalf("ParseResponseForTest: %v", err)
	}
	cc, err := x224.ParseConnectConfirm(got.X224)
	if err != nil {
		t.Fatalf("ParseConnectConfirm: %v", err)
	}
	if cc.Selected != x224.ProtocolSSL {
		t.Fatalf("браузеру названо %#x, а он примет только SSL", cc.Selected)
	}
	if len(got.CertChain) != 1 {
		t.Fatalf("цепочка сертификатов не доехала: %d", len(got.CertChain))
	}
}
