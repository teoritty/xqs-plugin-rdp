// Package credssp implements the client side of MS-CSSP — the very NLA that
// an RDP server demands before any graphics.
//
// The package is pure: it opens no connections and knows nothing about TLS.
// The exchange runs over an io.ReadWriter handed to it from outside. That is
// what lets the structure be checked against test vectors while the live
// chain is checked on the rig.
//
// The defect class here is special: a bug in the key binding or in credential
// packing does not give "doesn't work" — it gives silently weakened
// authentication. So everything checkable without a server is checked without
// a server.
package credssp

import (
	"encoding/asn1"
	"fmt"
)

// TSRequest (MS-CSSP 2.2.1):
//
//	TSRequest ::= SEQUENCE {
//	    version     [0] INTEGER,
//	    negoTokens  [1] NegoData      OPTIONAL,
//	    authInfo    [2] OCTET STRING  OPTIONAL,
//	    pubKeyAuth  [3] OCTET STRING  OPTIONAL,
//	    errorCode   [4] INTEGER       OPTIONAL,
//	    clientNonce [5] OCTET STRING  OPTIONAL
//	}
//
//	NegoData ::= SEQUENCE OF SEQUENCE { negoToken [0] OCTET STRING }
type TSRequest struct {
	Version     int
	NegoToken   []byte
	AuthInfo    []byte
	PubKeyAuth  []byte
	ErrorCode   int
	HasError    bool
	ClientNonce []byte
}

type negoItem struct {
	Token []byte `asn1:"explicit,tag:0"`
}

// Two projections over the tags instead of one, for the same reason as in
// internal/cleanpath: client and server send different subsets of the fields.
//
// Concretely: only the server sends errorCode. In a single shared struct
// Go-ASN.1 would encode it as zero in every one of our messages (omitempty
// on serialization only works for slices), i.e. every request would report a
// nonexistent status to the server.
//
// On parsing, conversely, every field must be optional: omitempty has no
// effect on decoding, and without optional the decoder demands a field the
// message does not carry.
type tsRequestClientDER struct {
	Version     int        `asn1:"explicit,tag:0"`
	NegoTokens  []negoItem `asn1:"explicit,tag:1,omitempty"`
	AuthInfo    []byte     `asn1:"explicit,tag:2,omitempty"`
	PubKeyAuth  []byte     `asn1:"explicit,tag:3,omitempty"`
	ClientNonce []byte     `asn1:"explicit,tag:5,omitempty"`
}

type tsRequestWireDER struct {
	Version     int        `asn1:"explicit,tag:0"`
	NegoTokens  []negoItem `asn1:"explicit,tag:1,optional,omitempty"`
	AuthInfo    []byte     `asn1:"explicit,tag:2,optional,omitempty"`
	PubKeyAuth  []byte     `asn1:"explicit,tag:3,optional,omitempty"`
	ErrorCode   int        `asn1:"explicit,tag:4,optional"`
	ClientNonce []byte     `asn1:"explicit,tag:5,optional,omitempty"`
}

// Marshal encodes a TSRequest to DER.
func (r TSRequest) Marshal() ([]byte, error) {
	d := tsRequestClientDER{
		Version:     r.Version,
		AuthInfo:    r.AuthInfo,
		PubKeyAuth:  r.PubKeyAuth,
		ClientNonce: r.ClientNonce,
	}
	if len(r.NegoToken) > 0 {
		d.NegoTokens = []negoItem{{Token: r.NegoToken}}
	}
	out, err := asn1.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("credssp: сборка TSRequest: %w", err)
	}
	return out, nil
}

// UnmarshalTSRequest parses a TSRequest.
//
// A tail after the SEQUENCE is an error: TSRequests travel inside TLS back to
// back with the following data, and extra bytes mean we got the message
// boundary wrong.
func UnmarshalTSRequest(b []byte) (TSRequest, error) {
	var d tsRequestWireDER
	rest, err := asn1.Unmarshal(b, &d)
	if err != nil {
		return TSRequest{}, fmt.Errorf("credssp: разбор TSRequest: %w", err)
	}
	if len(rest) != 0 {
		return TSRequest{}, fmt.Errorf("credssp: после TSRequest осталось %d байт", len(rest))
	}
	r := TSRequest{
		Version:     d.Version,
		AuthInfo:    d.AuthInfo,
		PubKeyAuth:  d.PubKeyAuth,
		ClientNonce: d.ClientNonce,
		ErrorCode:   d.ErrorCode,
		// A missing errorCode and errorCode = 0 are indistinguishable after
		// parsing. In practice it does not matter: NTSTATUS 0 is success, and
		// the server sends the field only on failure. But one must not rely on
		// "the field is present", so a nonzero value is the error marker.
		HasError: d.ErrorCode != 0,
	}
	// negoTokens is a SEQUENCE OF, but in NLA there is always exactly one
	// element. More than one means we are reading something other than what we
	// think.
	switch len(d.NegoTokens) {
	case 0:
	case 1:
		r.NegoToken = d.NegoTokens[0].Token
	default:
		return TSRequest{}, fmt.Errorf("credssp: в negoTokens %d элементов, ожидался один", len(d.NegoTokens))
	}
	return r, nil
}
