package transport_test

import (
	"testing"

	"xqs-plugin-rdp/internal/transport"
)

// recordingSender remembers the slice itself, not its contents: this checks
// memory ownership, not bytes.
type recordingSender struct {
	frames [][]byte
}

func (s *recordingSender) SendChannelFrame(_ uint32, payload []byte) error {
	s.frames = append(s.frames, payload)
	return nil
}

// Conn hands the sender the caller's slice WITHOUT a copy — that is a
// decision, not an oversight, and it rests on the FrameSender contract: the
// frame goes out synchronously.
//
// The test pins both halves. If a copy is ever reinstated "just in case",
// here comes 32 KB of garbage per frame — exactly what caused the stall
// during a frame burst.
func TestWritePassesTheCallersBufferWithoutCopying(t *testing.T) {
	sender := &recordingSender{}
	conn := transport.NewConn(1, transport.Addr{}, sender,
		transport.NewSendWindow(4), transport.NewRecvWindow(8, func(int) {}), 64<<10, 4)
	defer conn.Close()

	payload := []byte("кадр")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(sender.frames) != 1 {
		t.Fatalf("фреймов %d, ожидался 1", len(sender.frames))
	}
	if &sender.frames[0][0] != &payload[0] {
		t.Fatal("фрейм скопирован — контракт FrameSender позволяет обойтись без этого")
	}
}

// A large write is cut to the frame ceiling, and every chunk is the caller's
// window, not new memory. The core counts exceeding the ceiling as a protocol
// violation and kills the process, so cutting is precisely our job.
func TestWriteSplitsAtTheFrameCeilingWithoutCopying(t *testing.T) {
	sender := &recordingSender{}
	const maxFrame = 1024
	conn := transport.NewConn(1, transport.Addr{}, sender,
		transport.NewSendWindow(8), transport.NewRecvWindow(8, func(int) {}), maxFrame, 4)
	defer conn.Close()

	payload := make([]byte, maxFrame*2+7)
	for i := range payload {
		payload[i] = byte(i)
	}
	n, err := conn.Write(payload)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(payload) {
		t.Fatalf("записано %d из %d", n, len(payload))
	}
	if len(sender.frames) != 3 {
		t.Fatalf("фреймов %d, ожидалось 3", len(sender.frames))
	}
	for i, f := range sender.frames {
		if len(f) > maxFrame {
			t.Fatalf("фрейм %d длиной %d — сверх потолка %d", i, len(f), maxFrame)
		}
	}
	if &sender.frames[0][0] != &payload[0] {
		t.Fatal("первый кусок скопирован")
	}
	if &sender.frames[1][0] != &payload[maxFrame] {
		t.Fatal("второй кусок не является окном исходного буфера")
	}
}
