package transport_test

import (
	"testing"

	"xqs-plugin-rdp/internal/transport"
)

// discardSender is a frame sink with no cost of its own: we measure the
// channel write path, not the speed of io.Discard.
type discardSender struct{ n int }

func (d *discardSender) SendChannelFrame(_ uint32, payload []byte) error {
	d.n += len(payload)
	return nil
}

// BenchmarkConnWrite measures the hot path: what happens on EVERY RDP frame
// on its way to the browser. Nanoseconds matter less here than allocations:
// during a frame burst it is exactly they that turn into garbage-collector
// work and a stall.
func BenchmarkConnWrite(b *testing.B) {
	sizes := map[string]int{
		"12KiB": 12 << 10,
		"32KiB": 32 << 10,
	}
	for name, size := range sizes {
		b.Run(name, func(b *testing.B) {
			sender := &discardSender{}
			// Credit is ample by construction: the path without waiting is measured.
			sendWin := transport.NewSendWindow(b.N + 16)
			recvWin := transport.NewRecvWindow(8, func(int) {})
			conn := transport.NewConn(1, transport.Addr{}, sender, sendWin, recvWin, 64<<10, 8)
			defer conn.Close()

			payload := make([]byte, size)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := conn.Write(payload); err != nil {
					b.Fatalf("Write: %v", err)
				}
			}
		})
	}
}
