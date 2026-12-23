package x224_test

import (
	"bytes"
	"errors"
	"testing"

	"xqs-plugin-rdp/internal/x224"
)

// These bytes were captured from a live Windows server and from ironrdp-web,
// not derived from documentation: the protocol allows variants, and these two
// are exactly what the plugin sits between.
var (
	// A real Windows server's answer to an SSL|HYBRID request.
	liveConfirmHybrid = []byte{
		0x03, 0x00, 0x00, 0x13,
		0x0e, 0xd0, 0x00, 0x00, 0x12, 0x34, 0x00,
		0x02, 0x1f, 0x08, 0x00, 0x02, 0x00, 0x00, 0x00,
	}
	// The same server's answer to a bare SSL request: NEG_FAILURE 0x5 =
	// HYBRID_REQUIRED_BY_SERVER.
	liveFailureHybridRequired = []byte{
		0x03, 0x00, 0x00, 0x13,
		0x0e, 0xd0, 0x00, 0x00, 0x12, 0x34, 0x00,
		0x03, 0x00, 0x08, 0x00, 0x05, 0x00, 0x00, 0x00,
	}
)

func TestParseConfirmReadsLiveServerResponse(t *testing.T) {
	cc, err := x224.ParseConnectConfirm(liveConfirmHybrid)
	if err != nil {
		t.Fatalf("ParseConnectConfirm: %v", err)
	}
	if cc.Selected != x224.ProtocolHybrid {
		t.Fatalf("Selected = %#x, ожидался HYBRID", cc.Selected)
	}
	if cc.Flags != 0x1f {
		t.Fatalf("Flags = %#x, ожидался 0x1f", cc.Flags)
	}
}

// NEG_FAILURE is not a "parse error" but a parsed refusal from the server
// carrying a code. The user needs the code, not "connection failed".
func TestParseConfirmSurfacesNegotiationFailure(t *testing.T) {
	_, err := x224.ParseConnectConfirm(liveFailureHybridRequired)
	if err == nil {
		t.Fatal("NEG_FAILURE обязан быть ошибкой")
	}
	var nf *x224.NegotiationFailure
	if !errors.As(err, &nf) {
		t.Fatalf("err типа %T, ожидался *x224.NegotiationFailure", err)
	}
	if nf.Code != x224.FailureHybridRequiredByServer {
		t.Fatalf("Code = %#x, ожидался HYBRID_REQUIRED_BY_SERVER", nf.Code)
	}
	if !bytes.Contains([]byte(nf.Error()), []byte("NLA")) {
		t.Fatalf("текст ошибки не объясняет причину: %q", nf.Error())
	}
}

func TestParseRequestReadsBrowserRequest(t *testing.T) {
	// ironrdp-web's request with enableCredssp(false): cookie + NEG_REQ with SSL.
	cookie := []byte("Cookie: mstshash=spike\r\n")
	body := append([]byte{0xE0, 0x00, 0x00, 0x00, 0x00, 0x00}, cookie...)
	body = append(body, 0x01, 0x00, 0x08, 0x00, 0x01, 0x00, 0x00, 0x00)
	total := 4 + 1 + len(body)
	cr := append([]byte{0x03, 0x00, byte(total >> 8), byte(total), byte(len(body))}, body...)

	got, err := x224.ParseConnectRequest(cr)
	if err != nil {
		t.Fatalf("ParseConnectRequest: %v", err)
	}
	if got.Requested != x224.ProtocolSSL {
		t.Fatalf("Requested = %#x", got.Requested)
	}
	if !bytes.Contains(got.Variable, cookie) {
		t.Fatal("cookie потерян: он обязан доехать до сервера как есть")
	}
}

// The rewrite towards the server: exactly HYBRID, no HYBRID_EX.
//
// A live server picks HYBRID_EX when it is offered, and HYBRID_EX adds an
// extra Early User Authorization Result PDU after CredSSP — a piece of state
// we have no way to service and no reason to introduce.
func TestRewriteRequestAsksForHybridOnly(t *testing.T) {
	cookie := []byte("Cookie: mstshash=spike\r\n")
	body := append([]byte{0xE0, 0x00, 0x00, 0x00, 0x00, 0x00}, cookie...)
	body = append(body, 0x01, 0x00, 0x08, 0x00, 0x01, 0x00, 0x00, 0x00)
	total := 4 + 1 + len(body)
	cr := append([]byte{0x03, 0x00, byte(total >> 8), byte(total), byte(len(body))}, body...)

	out, err := x224.RewriteRequestForServer(cr)
	if err != nil {
		t.Fatalf("RewriteRequestForServer: %v", err)
	}
	got, err := x224.ParseConnectRequest(out)
	if err != nil {
		t.Fatalf("перезаписанный CR не разбирается: %v", err)
	}
	if got.Requested != x224.ProtocolHybrid {
		t.Fatalf("Requested = %#x, ожидался ровно HYBRID (0x2)", got.Requested)
	}
	if got.Requested&x224.ProtocolHybridEx != 0 {
		t.Fatal("HYBRID_EX не должен запрашиваться")
	}
	if !bytes.Contains(out, cookie) {
		t.Fatal("cookie обязан пережить перезапись: сервер по нему маршрутизирует")
	}
}

// A CR without NEG_REQ means standard RDP security. Silently appending a
// NEG_REQ is not allowed: the length would change, and that is no longer a
// "field rewrite".
func TestRewriteRequestRejectsRequestWithoutNegReq(t *testing.T) {
	cr := []byte{0x03, 0x00, 0x00, 0x0B, 0x06, 0xE0, 0x00, 0x00, 0x00, 0x00, 0x00}
	if _, err := x224.RewriteRequestForServer(cr); err == nil {
		t.Fatal("CR без NEG_REQ обязан быть отказом, а не молчаливой дописью")
	}
}

func TestParseConfirmRejectsMalformed(t *testing.T) {
	cases := map[string][]byte{
		"пусто":            {},
		"обрыв в TPKT":     {0x03, 0x00},
		"не TPKT":          {0x04, 0x00, 0x00, 0x0B, 0x06, 0xD0, 0x00, 0x00, 0x00, 0x00, 0x00},
		"length > буфера":  {0x03, 0x00, 0xFF, 0xFF, 0x0E, 0xD0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x08, 0x00, 0x01, 0x00, 0x00, 0x00},
		"это CR, а не CC":  {0x03, 0x00, 0x00, 0x0B, 0x06, 0xE0, 0x00, 0x00, 0x00, 0x00, 0x00},
		"NEG_RSP обрезан":  {0x03, 0x00, 0x00, 0x11, 0x0C, 0xD0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x08, 0x00, 0x01, 0x00},
		"NEG_RSP длина!=8": {0x03, 0x00, 0x00, 0x13, 0x0E, 0xD0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x09, 0x00, 0x01, 0x00, 0x00, 0x00},
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := x224.ParseConnectConfirm(b); err == nil {
				t.Fatal("обязана быть ошибка")
			}
		})
	}
}

// A server that answers without NEG_RSP has chosen standard RDP security.
// That is a downgrade: the user asked for NLA, and we must not continue.
func TestParseConfirmWithoutNegRspIsStandardSecurity(t *testing.T) {
	cc, err := x224.ParseConnectConfirm([]byte{0x03, 0x00, 0x00, 0x0B, 0x06, 0xD0, 0x00, 0x00, 0x00, 0x00, 0x00})
	if err != nil {
		t.Fatalf("ParseConnectConfirm: %v", err)
	}
	if cc.Selected != x224.ProtocolRDP {
		t.Fatalf("Selected = %#x, ожидался ProtocolRDP", cc.Selected)
	}
}

// The one function entrusted with deciding whether the server's choice is
// acceptable. It is separate with a speaking name so the downgrade cannot be
// missed by inattention in a long chain of ifs.
func TestRequireHybrid(t *testing.T) {
	cases := []struct {
		selected uint32
		ok       bool
	}{
		{x224.ProtocolHybrid, true},
		{x224.ProtocolRDP, false},
		{x224.ProtocolSSL, false},
		{x224.ProtocolHybridEx, false},
	}
	for _, tc := range cases {
		err := x224.RequireHybrid(tc.selected)
		if tc.ok && err != nil {
			t.Fatalf("selected=%#x: %v", tc.selected, err)
		}
		if !tc.ok && err == nil {
			t.Fatalf("selected=%#x обязан быть отказом: пользователь просил NLA", tc.selected)
		}
	}
}

// Every failure code must have a human-readable text. The NegotiationFailure
// type exists precisely so the user sees a cause instead of "connection
// failed", and silently skipping a code defeats it.
func TestEveryFailureCodeHasText(t *testing.T) {
	codes := []uint32{
		x224.FailureSSLRequiredByServer,
		x224.FailureSSLNotAllowedByServer,
		x224.FailureSSLCertNotOnServer,
		x224.FailureInconsistentFlags,
		x224.FailureHybridRequiredByServer,
		x224.FailureSSLWithUserAuthRequired,
	}
	for _, c := range codes {
		msg := (&x224.NegotiationFailure{Code: c}).Error()
		if bytes.Contains([]byte(msg), []byte("неизвестная причина")) {
			t.Fatalf("код %#x не описан: %q", c, msg)
		}
	}
	// And an unknown code must honestly call itself unknown, not stay silent.
	if msg := (&x224.NegotiationFailure{Code: 0xFF}).Error(); !bytes.Contains([]byte(msg), []byte("неизвестная")) {
		t.Fatalf("неизвестный код описан как %q", msg)
	}
}

// RequireHybrid explains what exactly the server chose: "not NLA" without
// details tells the user nothing.
func TestRequireHybridNamesWhatServerChose(t *testing.T) {
	cases := map[uint32]string{
		x224.ProtocolRDP:      "standard RDP security",
		x224.ProtocolSSL:      "TLS без NLA",
		x224.ProtocolHybridEx: "NLA-EX",
		0x40:                  "неизвестный протокол",
	}
	for sel, want := range cases {
		err := x224.RequireHybrid(sel)
		if err == nil {
			t.Fatalf("selected=%#x обязан быть отказом", sel)
		}
		if !bytes.Contains([]byte(err.Error()), []byte(want)) {
			t.Fatalf("selected=%#x: %q не содержит %q", sel, err.Error(), want)
		}
	}
}
