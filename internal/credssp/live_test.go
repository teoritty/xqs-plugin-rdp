package credssp_test

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"xqs-plugin-rdp/internal/credssp"
	"xqs-plugin-rdp/internal/trust"
	"xqs-plugin-rdp/internal/x224"
)

// A live CredSSP check against a real NLA server.
//
// It is off by default and enabled by environment variables:
//
//	XQS_RDP_TEST_HOST=<host>:3389
//	XQS_RDP_TEST_USER=...
//	XQS_RDP_TEST_PASS=...
//	XQS_RDP_TEST_DOMAIN=...        (optional)
//
// Why it is needed at all. Everything else in this package is checked
// structurally: DER round-trip, hashes against an independent computation,
// UTF-16 encoding. But whether the CHAIN holds — message order, the
// "signature before data" order in the GSS wrapper, the moment the nonce is
// sent — structural tests cannot verify any of that. There are no public
// MS-CSSP vectors. The only judge here is the server.
//
// Why it is not in CI by default: it needs real credentials, and those cannot
// live in the repository.
func TestLiveCredSSP(t *testing.T) {
	host := os.Getenv("XQS_RDP_TEST_HOST")
	user := os.Getenv("XQS_RDP_TEST_USER")
	pass := os.Getenv("XQS_RDP_TEST_PASS")
	if host == "" || user == "" {
		t.Skip("XQS_RDP_TEST_HOST / XQS_RDP_TEST_USER не заданы — живая проверка пропущена")
	}

	conn, err := net.DialTimeout("tcp", host, 10*time.Second)
	if err != nil {
		t.Fatalf("подключение к %s: %v", host, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatalf("дедлайн: %v", err)
	}

	// 1. X.224: ask for HYBRID, the way the plugin will.
	cr, err := x224.RewriteRequestForServer(browserStyleRequest())
	if err != nil {
		t.Fatalf("RewriteRequestForServer: %v", err)
	}
	if _, err := conn.Write(cr); err != nil {
		t.Fatalf("отправка X.224 CR: %v", err)
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("чтение X.224 CC: %v", err)
	}
	cc, err := x224.ParseConnectConfirm(buf[:n])
	if err != nil {
		t.Fatalf("ParseConnectConfirm: %v", err)
	}
	if err := x224.RequireHybrid(cc.Selected); err != nil {
		t.Fatalf("сервер не выбрал NLA: %v", err)
	}
	t.Logf("X.224: сервер выбрал HYBRID, флаги %#x", cc.Flags)

	// 2. TLS. Certificate verification by crypto/tls is deliberately off:
	// RDP servers are self-signed, and authenticity is established by
	// internal/trust via the fingerprint, not by a trust chain they do not have.
	//
	// MaxVersion TLS 1.2 mirrors the production config (proxy.nlaTLSConfig):
	// Windows 11 aborts the TLS connection as soon as CredSSP attaches to a
	// TLS 1.3 session, so testing the CredSSP chain over 1.3 tests nothing.
	// Set XQS_RDP_TEST_MAX_TLS=1.3 to reproduce that abort on purpose.
	tlsCfg := &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12} //nolint:gosec // authenticity is checked by fingerprint below
	if os.Getenv("XQS_RDP_TEST_MAX_TLS") == "1.3" {
		tlsCfg.MaxVersion = tls.VersionTLS13
	}
	tlsConn := tls.Client(conn, tlsCfg)
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS: %v", err)
	}
	certs := tlsConn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		t.Fatal("сервер не прислал сертификат")
	}
	fp, err := trust.Fingerprint(certs[0].Raw)
	if err != nil {
		t.Fatalf("Fingerprint: %v", err)
	}
	t.Logf("TLS: %s, отпечаток сервера %s", tls.VersionName(tlsConn.ConnectionState().Version), fp)

	// 3. CredSSP over TLS.
	// The binding is computed over the BIT STRING contents, not the whole SPKI
	// — see trust.SubjectPublicKey.
	pubKey, err := trust.SubjectPublicKey(certs[0].Raw)
	if err != nil {
		t.Fatalf("SubjectPublicKey: %v", err)
	}
	err = credssp.Authenticate(tlsConn, pubKey, credssp.Credentials{
		Domain:   os.Getenv("XQS_RDP_TEST_DOMAIN"),
		Username: user,
		Password: []byte(pass),
	})
	if err == nil {
		t.Log("CredSSP: аутентификация ПРОШЛА — цепочка сошлась целиком")
		return
	}

	// Refusal on the credentials is also a result, and a good one: it means the
	// server parsed our TSRequests, completed NTLM and answered on the merits.
	// Only failing to reach this point counts as a failure.
	var rejected *credssp.ErrRejected
	if errors.As(err, &rejected) {
		t.Fatalf("CredSSP: %v. Дойдя до этого места, сервер уже разобрал наши TSRequest "+
			"и довёл NTLM до конца — формат сообщений верен. "+
			"Проверьте XQS_RDP_TEST_USER / XQS_RDP_TEST_PASS.", rejected)
	}
	t.Fatalf("CredSSP: %v", err)
}

// browserStyleRequest builds an X.224 Connection Request in the same shape
// ironrdp-web sends: cookie + NEG_REQ with SSL only.
func browserStyleRequest() []byte {
	cookie := []byte("Cookie: mstshash=xqs\r\n")
	body := append([]byte{0xE0, 0x00, 0x00, 0x00, 0x00, 0x00}, cookie...)
	body = append(body, 0x01, 0x00, 0x08, 0x00, 0x01, 0x00, 0x00, 0x00)
	total := 4 + 1 + len(body)
	return append([]byte{0x03, 0x00, byte(total >> 8), byte(total), byte(len(body))}, body...)
}
