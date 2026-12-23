package ipc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrProtocol marks a violation after which continuing is impossible.
//
// The core does not answer a protocol violation with an error: it closes
// stdio and kills the process, then restarts us (up to three times). So we
// have no right to a lenient parser — any ambiguity on our side turns into a
// restart loop the user sees as a flickering plugin.
//
// A stream break at a frame boundary does NOT belong to this class: it is the
// normal end of a process's life, and the two must not be confused.
var ErrProtocol = errors.New("ipc: protocol violation")

const headerLen = 9

// Frame is one message on the bus. ChannelID == 0 means the JSON-RPC control
// plane.
type Frame struct {
	Kind      byte
	ChannelID uint32
	Payload   []byte
}

// ReadFrame reads exactly one frame.
//
// Returns io.EOF at a clean boundary, io.ErrUnexpectedEOF on a break inside a
// frame, and ErrProtocol on a violation.
func ReadFrame(r io.Reader) (Frame, error) {
	var h [headerLen]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		// ReadFull returns ErrUnexpectedEOF on a partial header and EOF on an
		// empty stream. Both are end of stream, not a violation.
		return Frame{}, err
	}
	n := binary.BigEndian.Uint32(h[0:4])
	kind := h[4]
	channelID := binary.BigEndian.Uint32(h[5:9])

	limit, ok := maxPayload(kind)
	if !ok {
		return Frame{}, fmt.Errorf("%w: неизвестный kind %#x", ErrProtocol, kind)
	}
	// Checked BEFORE allocating: the length comes from the untrusted side, and
	// a trusting make() here means an OOM on someone else's command.
	if n > uint32(limit) {
		return Frame{}, fmt.Errorf("%w: длина %d сверх потолка %d для kind %#x", ErrProtocol, n, limit, kind)
	}
	if exactPayload(kind) && int(n) != limit {
		return Frame{}, fmt.Errorf("%w: kind %#x требует ровно %d байт, получено %d", ErrProtocol, kind, limit, n)
	}

	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			// The header promised n bytes, the stream ended sooner.
			return Frame{}, io.ErrUnexpectedEOF
		}
		return Frame{}, err
	}
	return Frame{Kind: kind, ChannelID: channelID, Payload: payload}, nil
}

// WriteFrame writes exactly one frame, refusing anything the core would
// consider a violation. Refusing here is cheaper than a killed process there.
func WriteFrame(w io.Writer, f Frame) error {
	limit, ok := maxPayload(f.Kind)
	if !ok {
		return fmt.Errorf("%w: неизвестный kind %#x", ErrProtocol, f.Kind)
	}
	if len(f.Payload) > limit {
		return fmt.Errorf("%w: payload %d сверх потолка %d для kind %#x", ErrProtocol, len(f.Payload), limit, f.Kind)
	}
	if exactPayload(f.Kind) && len(f.Payload) != limit {
		return fmt.Errorf("%w: kind %#x требует ровно %d байт, получено %d", ErrProtocol, f.Kind, limit, len(f.Payload))
	}

	var h [headerLen]byte
	binary.BigEndian.PutUint32(h[0:4], uint32(len(f.Payload)))
	h[4] = f.Kind
	binary.BigEndian.PutUint32(h[5:9], f.ChannelID)
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(f.Payload)
	return err
}
