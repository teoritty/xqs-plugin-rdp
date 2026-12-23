package transport_test

import (
	"runtime"
	"testing"

	"xqs-plugin-rdp/internal/transport"
)

type countingSender struct{ frames int }

func (s *countingSender) SendChannelFrame(_ uint32, _ []byte) error {
	s.frames++
	return nil
}

// A long session must not leave goroutines behind.
//
// Earlier, every frame spawned a watchdog goroutine and a channel — thousands
// per second of video. They did finish, but you paid for them exactly when
// there are many frames, i.e. during a burst. The test guards precisely this:
// the write path with credit available must be goroutine-free.
func TestWriteDoesNotSpawnGoroutinesPerFrame(t *testing.T) {
	sender := &countingSender{}
	const frames = 50000
	conn := transport.NewConn(1, transport.Addr{}, sender,
		transport.NewSendWindow(frames+8), transport.NewRecvWindow(8, func(int) {}), 64<<10, 8)
	defer conn.Close()

	payload := make([]byte, 4096)
	runtime.GC()
	before := runtime.NumGoroutine()

	for i := 0; i < frames; i++ {
		if _, err := conn.Write(payload); err != nil {
			t.Fatalf("Write %d: %v", i, err)
		}
	}

	runtime.GC()
	after := runtime.NumGoroutine()
	if sender.frames != frames {
		t.Fatalf("отправлено %d кадров из %d", sender.frames, frames)
	}
	// A tolerance for the scheduler, but not for a goroutine-per-frame: that
	// would give orders of magnitude.
	if after > before+5 {
		t.Fatalf("горутин было %d, стало %d — путь записи их плодит", before, after)
	}
}

// The same path, but without a single allocation: garbage per frame is
// garbage-collector work exactly during a frame burst.
func TestWriteAllocatesNothingPerFrame(t *testing.T) {
	sender := &countingSender{}
	conn := transport.NewConn(1, transport.Addr{}, sender,
		transport.NewSendWindow(1<<20), transport.NewRecvWindow(8, func(int) {}), 64<<10, 8)
	defer conn.Close()

	payload := make([]byte, 16<<10)
	got := testing.AllocsPerRun(200, func() {
		if _, err := conn.Write(payload); err != nil {
			t.Fatalf("Write: %v", err)
		}
	})
	if got != 0 {
		t.Fatalf("аллокаций на кадр: %.1f, ожидалось 0", got)
	}
}
