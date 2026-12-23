// Package cleanpath encodes and decodes the RDCleanPath PDU — the protocol
// ironrdp-web uses to talk to its proxy.
//
// The schema is taken from ironrdp-rdcleanpath
// (crates/ironrdp-rdcleanpath/src/lib.rs): a SEQUENCE with context-specific
// EXPLICIT tags.
//
//	[0] version            INTEGER
//	[1] error              RDCleanPathErr   OPTIONAL
//	[2] destination        UTF8String       OPTIONAL
//	[3] proxy_auth         UTF8String       OPTIONAL
//	[4] server_auth        UTF8String       OPTIONAL
//	[5] preconnection_blob UTF8String       OPTIONAL
//	[6] x224_connection_pdu OCTET STRING    OPTIONAL
//	[7] server_cert_chain  SEQUENCE OF OCTET STRING OPTIONAL
//	[9] server_addr        UTF8String       OPTIONAL
//
// The package is pure: no net, no io — bytes only.
package cleanpath

// Version — RDCleanPath VERSION_1 (BASE_VERSION 3389 + 1).
//
// The client checks it, and a mismatch it reports as a RDCleanPath error
// without details — i.e. there would be nothing to debug with. That is why
// the version is also checked on the receiving side.
const Version = 3390

// RDCleanPathErr error codes we send to the client.
const (
	ErrCodeGeneral = 0
)

// requestPDU and responsePDU are two projections of the same schema.
//
// The split is deliberate: request and response carry different subsets of
// the fields, and one shared struct with a dozen optional fields would let us
// build a response containing a destination field that must not be there. A
// type that cannot express a wrong message is cheaper than a check that the
// message is right.
type requestPDU struct {
	Version           int    `asn1:"explicit,tag:0"`
	Destination       string `asn1:"explicit,tag:2,utf8,optional"`
	ProxyAuth         string `asn1:"explicit,tag:3,utf8,optional"`
	ServerAuth        string `asn1:"explicit,tag:4,utf8,optional"`
	PreconnectionBlob string `asn1:"explicit,tag:5,utf8,optional"`
	X224              []byte `asn1:"explicit,tag:6,optional"`
}

type responsePDU struct {
	Version    int      `asn1:"explicit,tag:0"`
	X224       []byte   `asn1:"explicit,tag:6,omitempty"`
	CertChain  [][]byte `asn1:"explicit,tag:7,omitempty"`
	ServerAddr string   `asn1:"explicit,tag:9,utf8,omitempty"`
}

type errPDU struct {
	Version int      `asn1:"explicit,tag:0"`
	Err     errorSeq `asn1:"explicit,tag:1"`
}

// errorSeq carries only the code. The optional fields (httpStatusCode,
// wsaLastError, tlsAlertCode) exist in the schema, but encoding/asn1 would
// encode them as zero instead of omitting them — and zero in those fields is
// not "no value", it is a specific wrong status. Sending what we do not know
// is worse than sending nothing.
type errorSeq struct {
	ErrorCode int `asn1:"explicit,tag:0"`
}
