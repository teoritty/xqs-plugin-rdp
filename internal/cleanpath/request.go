package cleanpath

import (
	"encoding/asn1"
	"errors"
	"fmt"
)

var (
	// ErrTrailing — bytes remain after the SEQUENCE.
	ErrTrailing = errors.New("cleanpath: мусор после SEQUENCE")
	// ErrNoX224 — the request has no x224_connection_pdu. This is what the
	// VMConnect (Hyper-V) mode looks like, and we do not support it.
	ErrNoX224 = errors.New("cleanpath: в запросе нет x224_connection_pdu (режим VMConnect не поддерживается)")
	// ErrVersion — the PDU version is not ours.
	ErrVersion = errors.New("cleanpath: неподдерживаемая версия PDU")
)

// Request is the parsed browser request.
type Request struct {
	// X224 — the Connection Request the browser asks to be relayed to the
	// server.
	X224 []byte

	// Destination and ProxyAuth are parsed but MUST NOT be trusted.
	//
	// They are written by the iframe page — an untrusted boundary. The
	// connection address comes from session.connect.fields, where the user set
	// it through the host; this field is only good for cross-checking against
	// that and tearing the session down on mismatch. Authorization was already
	// done by the core's token, so ProxyAuth is not used at all.
	//
	// In Devolutions' reference implementation the address does come from
	// here — that suits them because their proxy serves arbitrary clients. It
	// does not suit us: a compromised iframe would make the plugin dial
	// anything on the local network under our allowArbitraryOutbound.
	Destination string
	ProxyAuth   string
}

// ParseRequest parses the browser's request.
//
// A tail after the SEQUENCE is an error: RDP bytes follow in this same
// stream, and leniency here would mean a desynchronization that surfaces far
// from where it started.
func ParseRequest(b []byte) (Request, error) {
	var p requestPDU
	rest, err := asn1.Unmarshal(b, &p)
	if err != nil {
		return Request{}, fmt.Errorf("cleanpath: разбор запроса: %w", err)
	}
	if len(rest) != 0 {
		return Request{}, ErrTrailing
	}
	if p.Version != Version {
		return Request{}, fmt.Errorf("%w: %d, ожидалась %d", ErrVersion, p.Version, Version)
	}
	if len(p.X224) == 0 {
		return Request{}, ErrNoX224
	}
	return Request{
		X224:        p.X224,
		Destination: p.Destination,
		ProxyAuth:   p.ProxyAuth,
	}, nil
}

// BuildRequestForTest builds a request of the same shape the browser sends.
// It exists only for tests: without it there is nothing to round-trip against.
func BuildRequestForTest(x224 []byte, destination, proxyAuth string) ([]byte, error) {
	return asn1.Marshal(requestPDU{
		Version:     Version,
		Destination: destination,
		ProxyAuth:   proxyAuth,
		X224:        x224,
	})
}
