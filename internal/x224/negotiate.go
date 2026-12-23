// Package x224 parses and builds X.224 Connection Request/Confirm together
// with the RDP Negotiation structure embedded in them (MS-RDPBCGR
// 2.2.1.1–2.2.1.2).
//
// The package is pure: it does not import net and works only on byte slices.
// That is exactly what makes it testable with table tests over bytes captured
// off the wire — no network, no server.
package x224

import (
	"encoding/binary"
	"fmt"
)

// Security protocols (MS-RDPBCGR 2.2.1.1.1).
const (
	ProtocolRDP      uint32 = 0x00000000 // standard RDP security
	ProtocolSSL      uint32 = 0x00000001
	ProtocolHybrid   uint32 = 0x00000002 // CredSSP
	ProtocolHybridEx uint32 = 0x00000008 // CredSSP + Early User Authorization Result
)

// Negotiation failure codes (MS-RDPBCGR 2.2.1.2.2).
const (
	FailureSSLRequiredByServer     uint32 = 0x00000001
	FailureSSLNotAllowedByServer   uint32 = 0x00000002
	FailureSSLCertNotOnServer      uint32 = 0x00000003
	FailureInconsistentFlags       uint32 = 0x00000004
	FailureHybridRequiredByServer  uint32 = 0x00000005
	FailureSSLWithUserAuthRequired uint32 = 0x00000006
)

const (
	tpktHeaderLen = 4
	tpktVersion   = 0x03
	tpduCR        = 0xE0
	tpduCC        = 0xD0
	negTypeReq    = 0x01
	negTypeRsp    = 0x02
	negTypeFail   = 0x03
	negLen        = 8 // NEG_REQ, NEG_RSP and NEG_FAILURE — all exactly 8 bytes
	fixedTPDULen  = 6 // code + DST-REF + SRC-REF + class
)

// ConnectRequest is a parsed X.224 Connection Request.
type ConnectRequest struct {
	// Requested — the protocols that were requested. Zero means standard RDP
	// security (the request carried no negotiation structure).
	Requested uint32
	// HasNegReq distinguishes "RDP(0) was requested" from "there was no
	// negotiation structure at all".
	HasNegReq bool
	// Flags from RDP_NEG_REQ.
	Flags byte
	// Variable — everything that precedes NEG_REQ: a routingToken or a Cookie.
	// The server routes by it, so it must arrive unchanged.
	Variable []byte
}

// ConnectConfirm is a parsed X.224 Connection Confirm.
type ConnectConfirm struct {
	// Selected — the protocol the server chose. ProtocolRDP means the response
	// carried no negotiation structure, i.e. standard RDP security.
	Selected uint32
	Flags    byte
}

// NegotiationFailure — the server refused the negotiation and named the reason.
//
// A dedicated type, not a string: the caller needs the code to tell "the
// server demands NLA" apart from "the server has no certificate", and the
// user needs a meaningful message instead of "connection failed".
type NegotiationFailure struct {
	Code uint32
}

func (e *NegotiationFailure) Error() string {
	return fmt.Sprintf("x224: сервер отклонил согласование (код %#x): %s", e.Code, failureText(e.Code))
}

func failureText(code uint32) string {
	switch code {
	case FailureSSLRequiredByServer:
		return "сервер требует TLS"
	case FailureSSLNotAllowedByServer:
		return "сервер не разрешает TLS"
	case FailureSSLCertNotOnServer:
		return "на сервере нет сертификата для TLS"
	case FailureInconsistentFlags:
		return "несовместимые флаги в запросе"
	case FailureHybridRequiredByServer:
		return "сервер требует NLA (CredSSP)"
	case FailureSSLWithUserAuthRequired:
		return "сервер требует TLS с авторизацией пользователя"
	default:
		return "неизвестная причина"
	}
}

// tpdu extracts the TPDU from the TPKT, checking both lengths. It also
// returns the full TPKT length so the caller can verify that nothing trails
// the packet.
func tpdu(b []byte) ([]byte, error) {
	if len(b) < tpktHeaderLen+1 {
		return nil, fmt.Errorf("x224: усечённый TPKT (%d байт)", len(b))
	}
	if b[0] != tpktVersion {
		return nil, fmt.Errorf("x224: TPKT версии %d, ожидалась 3", b[0])
	}
	total := int(binary.BigEndian.Uint16(b[2:4]))
	if total < tpktHeaderLen+1 || total > len(b) {
		return nil, fmt.Errorf("x224: TPKT length %d при буфере %d", total, len(b))
	}
	li := int(b[tpktHeaderLen])
	end := tpktHeaderLen + 1 + li
	if end > total {
		return nil, fmt.Errorf("x224: LI %d выходит за TPKT length %d", li, total)
	}
	t := b[tpktHeaderLen+1 : end]
	if len(t) < fixedTPDULen {
		return nil, fmt.Errorf("x224: TPDU короче фиксированной части (%d байт)", len(t))
	}
	return t, nil
}

// splitNegotiation separates the variable part (the cookie) from the
// negotiation structure. The structure, when present, is always the last
// 8 bytes of the TPDU.
func splitNegotiation(t []byte) (variable, neg []byte) {
	rest := t[fixedTPDULen:]
	if len(rest) < negLen {
		return rest, nil
	}
	candidate := rest[len(rest)-negLen:]
	switch candidate[0] {
	case negTypeReq, negTypeRsp, negTypeFail:
		return rest[:len(rest)-negLen], candidate
	default:
		return rest, nil
	}
}

// ParseConnectRequest parses an X.224 Connection Request.
func ParseConnectRequest(b []byte) (ConnectRequest, error) {
	t, err := tpdu(b)
	if err != nil {
		return ConnectRequest{}, err
	}
	if t[0] != tpduCR {
		return ConnectRequest{}, fmt.Errorf("x224: TPDU-код %#x, ожидался Connection Request", t[0])
	}
	variable, neg := splitNegotiation(t)
	if neg == nil {
		return ConnectRequest{Variable: variable}, nil
	}
	if neg[0] != negTypeReq {
		return ConnectRequest{}, fmt.Errorf("x224: в Connection Request структура типа %#x", neg[0])
	}
	if got := binary.LittleEndian.Uint16(neg[2:4]); got != negLen {
		return ConnectRequest{}, fmt.Errorf("x224: NEG_REQ length %d, ожидалось %d", got, negLen)
	}
	return ConnectRequest{
		Requested: binary.LittleEndian.Uint32(neg[4:8]),
		HasNegReq: true,
		Flags:     neg[1],
		Variable:  variable,
	}, nil
}

// ParseConnectConfirm parses an X.224 Connection Confirm.
//
// NEG_FAILURE comes back as *NegotiationFailure: a parsed refusal with a
// code, not a parse failure.
func ParseConnectConfirm(b []byte) (ConnectConfirm, error) {
	t, err := tpdu(b)
	if err != nil {
		return ConnectConfirm{}, err
	}
	if t[0] != tpduCC {
		return ConnectConfirm{}, fmt.Errorf("x224: TPDU-код %#x, ожидался Connection Confirm", t[0])
	}
	variable, neg := splitNegotiation(t)
	if neg == nil {
		// An empty tail is a legal answer: the server chose standard RDP
		// security.
		//
		// A non-empty tail that does not form a negotiation structure is
		// garbage, and it cannot be called "standard RDP security". The
		// refusal happens in both cases, but the user needs the right
		// diagnosis: "the server did not choose NLA" and "the server sent a
		// broken response" are different causes and are fixed differently.
		if len(variable) != 0 {
			return ConnectConfirm{}, fmt.Errorf("x224: в Connection Confirm %d байт, не образующих структуру согласования", len(variable))
		}
		return ConnectConfirm{Selected: ProtocolRDP}, nil
	}
	if got := binary.LittleEndian.Uint16(neg[2:4]); got != negLen {
		return ConnectConfirm{}, fmt.Errorf("x224: структура согласования length %d, ожидалось %d", got, negLen)
	}
	switch neg[0] {
	case negTypeRsp:
		return ConnectConfirm{Selected: binary.LittleEndian.Uint32(neg[4:8]), Flags: neg[1]}, nil
	case negTypeFail:
		return ConnectConfirm{}, &NegotiationFailure{Code: binary.LittleEndian.Uint32(neg[4:8])}
	default:
		return ConnectConfirm{}, fmt.Errorf("x224: в Connection Confirm структура типа %#x", neg[0])
	}
}
