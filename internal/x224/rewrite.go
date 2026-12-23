package x224

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrNoNegotiation — the Connection Request carried no negotiation structure.
var ErrNoNegotiation = errors.New("x224: в Connection Request нет RDP_NEG_REQ")

// RewriteRequestForServer rewrites the browser's requested protocols to
// HYBRID and to HYBRID only.
//
// This is half of the cutoff point: the browser does not do NLA (the page
// disables it with the enableCredssp flag), while we ask the server for NLA
// and perform it ourselves. The other half — the reply to the browser with
// selected = SSL and the MCS message patch: see proxy.browserResponse and
// mcs.go.
//
// HYBRID_EX is deliberately not requested even though the server supports it
// and would pick it (verified against a live Windows server with mandatory
// NLA): HYBRID_EX adds an Early User Authorization Result PDU after CredSSP,
// i.e. yet another piece of state in a machine that already terminates
// security. We ask only for what we know how to finish.
//
// The variable part (routingToken, Cookie) is carried over byte for byte: the
// server routes by it, and losing it would show up as "sometimes it just
// does not connect".
func RewriteRequestForServer(b []byte) ([]byte, error) {
	req, err := ParseConnectRequest(b)
	if err != nil {
		return nil, err
	}
	// Appending a NEG_REQ where there was none would change the length and the
	// meaning of the request, not just a field. Such a browser request means
	// standard RDP security, and that is a separate conversation, not our
	// case.
	if !req.HasNegReq {
		return nil, ErrNoNegotiation
	}
	return buildConnectRequest(req.Variable, req.Flags, ProtocolHybrid)
}

func buildConnectRequest(variable []byte, flags byte, requested uint32) ([]byte, error) {
	bodyLen := fixedTPDULen + len(variable) + negLen
	total := tpktHeaderLen + 1 + bodyLen
	if total > 0xFFFF {
		return nil, fmt.Errorf("x224: Connection Request %d байт не помещается в TPKT", total)
	}

	out := make([]byte, 0, total)
	out = append(out, tpktVersion, 0x00)
	out = binary.BigEndian.AppendUint16(out, uint16(total))
	out = append(out, byte(bodyLen)) // LI
	out = append(out, tpduCR, 0x00, 0x00, 0x00, 0x00, 0x00)
	out = append(out, variable...)
	out = append(out, negTypeReq, flags)
	out = binary.LittleEndian.AppendUint16(out, negLen)
	out = binary.LittleEndian.AppendUint32(out, requested)
	return out, nil
}

// RequireHybrid checks that the server chose exactly CredSSP.
//
// A separate function with a speaking name on purpose: this is the downgrade
// guard, and it must not dissolve into a chain of ifs where a future edit can
// miss it. Everything other than HYBRID is a refusal: the user asked for NLA,
// and continuing without it would pass off as a secure connection something
// that is not one.
func RequireHybrid(selected uint32) error {
	if selected == ProtocolHybrid {
		return nil
	}
	return fmt.Errorf("x224: сервер выбрал %s вместо NLA (CredSSP) — соединение не будет установлено", protocolName(selected))
}

func protocolName(p uint32) string {
	switch p {
	case ProtocolRDP:
		return "standard RDP security"
	case ProtocolSSL:
		return "TLS без NLA"
	case ProtocolHybrid:
		return "NLA (CredSSP)"
	case ProtocolHybridEx:
		return "NLA-EX (CredSSP + Early User Authorization)"
	default:
		return fmt.Sprintf("неизвестный протокол %#x", p)
	}
}
