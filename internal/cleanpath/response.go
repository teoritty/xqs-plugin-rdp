package cleanpath

import (
	"encoding/asn1"
	"fmt"
)

// BuildResponse builds the proxy's answer: the Connection Confirm, the
// server's certificate chain and its resolved address.
//
// The chain is returned for diagnostics, not for protection. With
// selected = SSL the client does not use it: public-key binding matters only
// for CredSSP, which does not exist on the browser ↔ plugin leg (verified
// against a live client: it did not notice a placeholder certificate).
// Server authentication is entirely the plugin's job — see internal/trust.
func BuildResponse(x224 []byte, certChain [][]byte, serverAddr string) ([]byte, error) {
	out, err := asn1.Marshal(responsePDU{
		Version:    Version,
		X224:       x224,
		CertChain:  certChain,
		ServerAddr: serverAddr,
	})
	if err != nil {
		return nil, fmt.Errorf("cleanpath: сборка ответа: %w", err)
	}
	return out, nil
}

// BuildError builds an error response — the only way to tell the browser why
// the connection failed. Without it the browser just shows a timeout.
func BuildError(code int) ([]byte, error) {
	out, err := asn1.Marshal(errPDU{
		Version: Version,
		Err:     errorSeq{ErrorCode: code},
	})
	if err != nil {
		return nil, fmt.Errorf("cleanpath: сборка ошибки: %w", err)
	}
	return out, nil
}

// Response is a parsed response. The plugin never receives responses (it only
// sends them), so parsing exists for tests: without it there is no way to
// check that what we build is actually readable.
type Response struct {
	Version    int
	X224       []byte
	CertChain  [][]byte
	ServerAddr string
}

// ParseResponseForTest parses a response we ourselves built.
func ParseResponseForTest(b []byte) (Response, error) {
	var p responsePDU
	rest, err := asn1.Unmarshal(b, &p)
	if err != nil {
		return Response{}, fmt.Errorf("cleanpath: разбор ответа: %w", err)
	}
	if len(rest) != 0 {
		return Response{}, ErrTrailing
	}
	return Response{
		Version:    p.Version,
		X224:       p.X224,
		CertChain:  p.CertChain,
		ServerAddr: p.ServerAddr,
	}, nil
}
