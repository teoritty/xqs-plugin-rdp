// Package proxy is the only place where x224, cleanpath, trust and credssp
// meet.
//
// The cutoff point lives here in full: the browser gets back a Connect
// Confirm with selected = SSL, and all of NLA happens here, between two
// untrusted sides. The rationale and the only exception to "we don't parse"
// are in mcs.go. After Handshake the plugin parses no bytes — raw relaying
// begins.
package proxy

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"xqs-plugin-rdp/internal/cleanpath"
	"xqs-plugin-rdp/internal/credssp"
	"xqs-plugin-rdp/internal/trust"
	"xqs-plugin-rdp/internal/x224"
)

// handshakeTimeout bounds the handshake as a whole.
//
// It adds up the dial, TLS and the three NTLM messages. Separate timeouts per
// step would give a sum that is impossible to state to the user; one shared
// timeout answers their only question — how long to wait.
const handshakeTimeout = 30 * time.Second

// Target is what we connect to. All of it comes from session.connect.fields,
// i.e. from the host, not from the browser.
type Target struct {
	// Address is "host:port". Taken ONLY from here. The address in the
	// RDCleanPath request is ignored: the iframe writes it, and trusting it
	// would mean a compromised page could make the plugin dial anything on
	// the local network under our allowArbitraryOutbound.
	Address string
	// VerifyPeer asks the core whether we trust whoever is on the other end.
	//
	// A function, not a fingerprint in a field: the user decides, the core
	// remembers. With per-session isolation the plugin has nowhere to
	// remember — the data directory lives for exactly one session — and
	// keeping trust here would promise what we cannot keep.
	//
	// nil — refuse to connect. A check that was forgotten in the wiring must
	// not silently turn into its absence.
	VerifyPeer  func(ctx context.Context, material []byte) (bool, error)
	Credentials credssp.Credentials
}

// ErrPeerNotTrusted — the core did not confirm the server.
//
// A distinct error, not a message: the caller must tell it apart from a
// failure. At this point the core has already asked the user and moved the
// session into a waiting-for-decision state, so reporting an error on top of
// that would overwrite the question already asked with "failed".
var ErrPeerNotTrusted = errors.New("proxy: сервер не подтверждён пользователем")

// ErrNoPeerVerifier — the target was built without a trust check.
var ErrNoPeerVerifier = errors.New("proxy: не задана проверка доверия к серверу")

// Handshake performs the handshake between the browser and the RDP server.
//
// browser is the open stream to the embed-iframe, server is raw TCP to the
// RDP server. Returns the stream to the server INSIDE TLS: raw relaying
// between it and browser is what follows.
//
// The step order is not reorderable. In particular, the fingerprint is
// checked BEFORE CredSSP: key pinning protects the conversation with whoever
// we are actually talking to, and starting authentication without yet
// knowing who is on the other end means presenting credentials to an unknown
// party.
func Handshake(ctx context.Context, browser, server net.Conn, target Target) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if deadline, ok := ctx.Deadline(); ok {
		_ = browser.SetDeadline(deadline)
		_ = server.SetDeadline(deadline)
	}

	req, err := readRequest(browser)
	if err != nil {
		return nil, err
	}

	// The address from the request is not used, but a mismatch with what the
	// host gave is worth seeing: either a substituted page or our
	// misunderstanding.
	if req.Destination != "" && req.Destination != target.Address {
		slog.Warn("proxy: браузер запросил другой адрес — игнорируется",
			"browserDestination", req.Destination, "hostDestination", target.Address)
	}

	leg, err := connectServer(ctx, server, req.X224, target)
	if err != nil {
		return nil, err
	}
	serverTLS := leg.tls

	resp, err := browserResponse(leg, target.Address)
	if err != nil {
		return nil, err
	}
	if _, err := browser.Write(resp); err != nil {
		return nil, fmt.Errorf("proxy: отправка RDCleanPath-ответа: %w", err)
	}

	// The last handshake step: the browser's first message is patched and
	// sent to the server. From here on the stream is not parsed at all.
	if err := forwardConnectInitial(browser, serverTLS, leg.selected); err != nil {
		return nil, err
	}

	// The handshake deadlines are cleared: from here the stream lives
	// without a shared deadline.
	_ = browser.SetDeadline(time.Time{})
	_ = server.SetDeadline(time.Time{})
	return serverTLS, nil
}

func readRequest(browser net.Conn) (cleanpath.Request, error) {
	raw, err := cleanpath.ReadMessage(browser)
	if err != nil {
		return cleanpath.Request{}, fmt.Errorf("proxy: чтение RDCleanPath-запроса: %w", err)
	}
	req, err := cleanpath.ParseRequest(raw)
	if err != nil {
		return cleanpath.Request{}, fmt.Errorf("proxy: разбор RDCleanPath-запроса: %w", err)
	}
	return req, nil
}

// serverLeg is the server half, brought up to relay readiness.
//
// A struct rather than three returns in a row: connectConfirm and chain are
// different things of the same shape ([]byte and [][]byte are easy to swap
// by eye, though not by the compiler), and both go to the browser in one
// response.
type serverLeg struct {
	tls   net.Conn
	chain [][]byte
	// selected is the protocol the server chose. It is not reported to the
	// browser (which would reject it), but it is exactly what the server
	// expects back in MCS.
	selected uint32
}

// nlaTLSConfig is the TLS config for the CredSSP leg.
//
// MaxVersion is TLS 1.2 on purpose, and this is not conservatism: the live
// Windows 11 (build 26300) RDP listener aborts the TLS connection with an
// internal_error alert the moment CredSSP attaches to a TLS 1.3 session —
// the first TSRequest never gets an answer. Over TLS 1.2 the same server
// completes NTLM and answers on the merits. Verified on localhost against
// that listener; the same cap is what FreeRDP (/tls:enforce:1.2), Boundary
// and every grdp fork ship. The listener is fine with 1.2 — nothing is lost
// except Schannel's post-handshake crash.
func nlaTLSConfig() *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // authenticity is checked by fingerprint, see connectServer
		MinVersion:         tls.VersionTLS12,
		MaxVersion:         tls.VersionTLS12,
	}
}

// connectServer brings the server half up to a relay-ready TLS stream.
func connectServer(ctx context.Context, server net.Conn, browserCR []byte, target Target) (serverLeg, error) {
	// 1. X.224: ask the server for NLA, whatever the browser asked for.
	cr, err := x224.RewriteRequestForServer(browserCR)
	if err != nil {
		return serverLeg{}, fmt.Errorf("proxy: перезапись Connection Request: %w", err)
	}
	if _, err := server.Write(cr); err != nil {
		return serverLeg{}, fmt.Errorf("proxy: отправка Connection Request: %w", err)
	}
	raw, err := x224.ReadPDU(server)
	if err != nil {
		return serverLeg{}, fmt.Errorf("proxy: чтение Connection Confirm: %w", err)
	}
	cc, err := x224.ParseConnectConfirm(raw)
	if err != nil {
		// NegotiationFailure arrives here as-is: it carries a code inside
		// that tells the user what to do.
		return serverLeg{}, fmt.Errorf("proxy: %w", err)
	}
	if err := x224.RequireHybrid(cc.Selected); err != nil {
		return serverLeg{}, fmt.Errorf("proxy: %w", err)
	}

	// 2. TLS. Chain verification via crypto/tls is disabled deliberately:
	// RDP servers are self-signed, they have no trust chain, and
	// authenticity is established by fingerprint — one line below, not
	// "sometime later".
	tlsConn := tls.Client(server, nlaTLSConfig())
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return serverLeg{}, fmt.Errorf("proxy: TLS с сервером: %w", err)
	}
	// Version name in the log: Windows 11 negotiates TLS 1.3 by default, and
	// CredSSP over TLS 1.3 with Schannel is a known abort — when the server
	// kills the first TSRequest, the version line is what tells the two
	// diagnoses apart.
	state := tlsConn.ConnectionState()
	slog.Debug("proxy: TLS с сервером согласован",
		"version", tls.VersionName(state.Version),
		"cipher", tls.CipherSuiteName(state.CipherSuite))
	certs := tlsConn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return serverLeg{}, errors.New("proxy: сервер не прислал сертификат")
	}

	// 3. Who is on the other end. Before CredSSP, not after.
	if err := verifyPeer(ctx, certs[0].Raw, target); err != nil {
		return serverLeg{}, err
	}

	// 4. NLA. The password never travels beyond this function.
	pubKey, err := trust.SubjectPublicKey(certs[0].Raw)
	if err != nil {
		return serverLeg{}, err
	}
	if err := credssp.Authenticate(tlsConn, pubKey, target.Credentials); err != nil {
		return serverLeg{}, err
	}

	chain := make([][]byte, 0, len(certs))
	for _, c := range certs {
		chain = append(chain, c.Raw)
	}
	return serverLeg{tls: tlsConn, chain: chain, selected: cc.Selected}, nil
}

// browserResponse assembles the RDCleanPath response for the browser.
//
// Connect Confirm names SSL, not what the server selected. This is not
// carelessness or simplification: the client advertises only SSL (the page
// turns CredSSP off) and rejects a response naming any other protocol —
// "client advertised SSL, but server selected HYBRID",
// ironrdp-connector/src/lib.rs:409. Verified on the live test rig: with
// HYBRID the client closes the socket without sending a byte.
//
// The price for this is a patch of one field in the first MCS message, see
// mcs.go.
//
// The flags are zero on purpose: they concern capabilities there is nothing
// to negotiate with the browser about.
func browserResponse(leg serverLeg, addr string) ([]byte, error) {
	return cleanpath.BuildResponse(connectConfirmForBrowser(), leg.chain, addr)
}

// connectConfirmForBrowser builds a Connection Confirm with selected = SSL.
func connectConfirmForBrowser() []byte {
	out := []byte{0x03, 0x00, 0x00, 0x13, 0x0E, 0xD0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02, 0x00, 0x08, 0x00}
	return binary.LittleEndian.AppendUint32(out, x224.ProtocolSSL)
}

// forwardConnectInitial takes the browser's first message after the cutoff
// point, fixes the protocol it advertises and sends it to the server.
//
// Exactly one TPKT packet is read: right after it comes the stream we no
// longer parse, and one extra read byte would steal it from the relay.
func forwardConnectInitial(browser io.Reader, server io.Writer, selected uint32) error {
	pdu, err := x224.ReadPDU(browser)
	if err != nil {
		return fmt.Errorf("proxy: чтение MCS Connect Initial: %w", err)
	}
	if !patchServerSelectedProtocol(pdu, selected) {
		// The field is optional. Not finding it, we move on: the server has
		// nothing to fault such a client with, and tearing the connection
		// down over the absence of something that never had to be there is
		// worse.
		slog.Warn("proxy: в MCS Connect Initial нет CS_CORE — протокол не исправлен")
	}
	if _, err := server.Write(pdu); err != nil {
		return fmt.Errorf("proxy: отправка MCS Connect Initial: %w", err)
	}
	return nil
}

// verifyPeer asks the core whether this is the right server.
//
// The material goes over in full; the core computes the fingerprint. Sending
// a ready-made fingerprint would allow showing the user one value while
// remembering another; here we compute the fingerprint only to name the
// server in the log.
func verifyPeer(ctx context.Context, certDER []byte, target Target) error {
	if target.VerifyPeer == nil {
		return ErrNoPeerVerifier
	}
	material, err := trust.PeerMaterial(certDER)
	if err != nil {
		return err
	}
	trusted, err := target.VerifyPeer(ctx, material)
	if err != nil {
		return fmt.Errorf("proxy: проверка доверия: %w", err)
	}
	if trusted {
		return nil
	}
	if fp, err := trust.Fingerprint(certDER); err == nil {
		slog.Info("proxy: сервер не подтверждён — ждём решения пользователя",
			"address", target.Address, "fingerprint", fp)
	}
	return ErrPeerNotTrusted
}

// ReportError tells the browser that the connection did not happen.
//
// Without this it shows a timeout: the page waits for an RDCleanPath
// response that will never come, and the user sees a blank screen instead of
// a reason. The error text is deliberately not passed here — RDCleanPathErr
// has no room for it, and inventing a channel for that would mean extending
// the format; the real reason goes into updateState and into the log.
func ReportError(browser io.Writer) {
	msg, err := cleanpath.BuildError(cleanpath.ErrCodeGeneral)
	if err != nil {
		slog.Error("proxy: не удалось собрать сообщение об ошибке", "err", err.Error())
		return
	}
	if _, err := browser.Write(msg); err != nil {
		slog.Debug("proxy: не удалось отправить ошибку браузеру", "err", err.Error())
	}
}
