package x224

import (
	"encoding/binary"
	"fmt"
	"io"
)

// MaxPDU is the ceiling for a single X.224 PDU.
//
// The length comes from a side we have not authenticated with yet. TPKT
// allows up to 65535 bytes, but an RDP handshake fits in low hundreds, and
// there is no reason to permit more than what actually occurs.
const MaxPDU = 4096

// ReadPDU reads exactly one TPKT packet.
//
// Reading "as much as is given" is not allowed: right after the Connection
// Confirm in the same stream comes the TLS ClientHello, and one extra byte
// read would take it out of crypto/tls's hands — showing up as an
// unexplained handshake failure.
func ReadPDU(r io.Reader) ([]byte, error) {
	var header [tpktHeaderLen]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, fmt.Errorf("x224: чтение заголовка TPKT: %w", err)
	}
	if header[0] != tpktVersion {
		return nil, fmt.Errorf("x224: TPKT версии %d, ожидалась 3", header[0])
	}
	total := int(binary.BigEndian.Uint16(header[2:4]))
	if total < tpktHeaderLen {
		return nil, fmt.Errorf("x224: TPKT length %d меньше заголовка", total)
	}
	if total > MaxPDU {
		return nil, fmt.Errorf("x224: TPKT length %d сверх потолка %d", total, MaxPDU)
	}
	out := make([]byte, total)
	copy(out, header[:])
	if _, err := io.ReadFull(r, out[tpktHeaderLen:]); err != nil {
		return nil, fmt.Errorf("x224: чтение тела TPKT: %w", err)
	}
	return out, nil
}
