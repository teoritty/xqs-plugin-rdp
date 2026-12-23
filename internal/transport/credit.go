// Package transport builds what the rest of the plugin needs on top of a core
// channel: credit windows and a full net.Conn.
//
// "Full" is not for show: crypto/tls works over this connection, and
// tls.Client accepts a net.Conn wholesale — deadlines and addresses included.
package transport

import (
	"context"
	"errors"
	"sync"
)

// ErrClosed — the window is closed; waiters were woken, new operations do not
// pass.
var ErrClosed = errors.New("transport: канал закрыт")

// SendWindow is the outbound half of a credit window.
//
// Its whole meaning: never send more than the receiver allowed. Exceeding it
// is not "a bit of extra traffic" but a protocol violation, for which the
// core closes stdio and kills the process. That is why at zero we wait, we do
// not slip through.
type SendWindow struct {
	mu     sync.Mutex
	cond   *sync.Cond
	credit int
	closed bool
}

func NewSendWindow(initial int) *SendWindow {
	w := &SendWindow{credit: initial}
	w.cond = sync.NewCond(&w.mu)
	return w
}

// TryAcquire takes credit if it is available right now, and never waits.
//
// It exists for the hot path: in a running session credit is usually there,
// and the full Acquire would spin up a watchdog goroutine and a channel per
// frame — thousands of goroutines per second during a burst, i.e. garbage
// collector work at exactly the moment it is least wanted.
func (w *SendWindow) TryAcquire() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.credit <= 0 {
		return false
	}
	w.credit--
	return true
}

// Acquire takes one credit, waiting if necessary.
//
// The wait is interrupted by context cancellation and by closing the window.
// The former matters no less than the latter: without it, closing a session
// would leave a sender hanging waiting for credit that nobody can grant
// anymore.
func (w *SendWindow) Acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.TryAcquire() {
		return nil
	}

	// sync.Cond cannot wake on a context, so we wake it ourselves. The
	// watchdog lives exactly as long as the wait.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			w.cond.Broadcast()
		case <-done:
		}
	}()

	w.mu.Lock()
	defer w.mu.Unlock()
	for {
		if w.closed {
			return ErrClosed
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.credit > 0 {
			w.credit--
			return nil
		}
		w.cond.Wait()
	}
}

// Grant adds credit issued by the receiver.
func (w *SendWindow) Grant(n int) {
	if n <= 0 {
		return
	}
	w.mu.Lock()
	w.credit += n
	w.mu.Unlock()
	w.cond.Broadcast()
}

func (w *SendWindow) Available() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.credit
}

func (w *SendWindow) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.cond.Broadcast()
}

// GrantFunc sends a credit update to the other side.
type GrantFunc func(n int)

// RecvWindow is the inbound half, and it is the more interesting one.
//
// The outbound half just keeps accounts. The inbound half is POLICY: holding
// grants back is the only lever of pressure on the source. Stopping to issue
// credit over the channel to the RDP server makes the core stop reading from
// TCP and the server slow down. The window coupling (relay/coupling) is built
// on exactly this, which is why Hold and Release are first-class operations
// here, equal to Consumed.
type RecvWindow struct {
	mu       sync.Mutex
	pending  int // consumed but not yet confirmed by granting
	holds    int
	grant    GrantFunc
	capacity int
}

func NewRecvWindow(capacity int, grant GrantFunc) *RecvWindow {
	return &RecvWindow{capacity: capacity, grant: grant}
}

// Consumed records that n frames were read and their window space is free.
//
// The grant goes out immediately unless the window is held. Stockpiling them
// "for efficiency" is not allowed: an unissued grant is a stalled source, and
// latency here turns into a frozen picture, not into traffic savings.
func (r *RecvWindow) Consumed(n int) {
	if n <= 0 {
		return
	}
	r.mu.Lock()
	r.pending += n
	send := 0
	if r.holds == 0 {
		send, r.pending = r.pending, 0
	}
	grant := r.grant
	r.mu.Unlock()

	if send > 0 && grant != nil {
		grant(send)
	}
}

// Hold holds grants back. Nested: the coupling is allowed to press the window
// from several places, and one release must not drop all of the pressure.
func (r *RecvWindow) Hold() {
	r.mu.Lock()
	r.holds++
	r.mu.Unlock()
}

// Release drops one hold and, if it was the last, flushes everything
// accumulated.
//
// A superfluous Release is a caller defect, but it must not drive the counter
// negative: then the next Hold would not take effect, and the window would
// stop holding at all. A silent failure is worse than the error itself.
func (r *RecvWindow) Release() {
	r.mu.Lock()
	if r.holds > 0 {
		r.holds--
	}
	send := 0
	if r.holds == 0 {
		send, r.pending = r.pending, 0
	}
	grant := r.grant
	r.mu.Unlock()

	if send > 0 && grant != nil {
		grant(send)
	}
}

// Held reports whether the window is being held. Needed by the coupling and
// by diagnostics.
func (r *RecvWindow) Held() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holds > 0
}

// Capacity is the window size granted at open time.
func (r *RecvWindow) Capacity() int { return r.capacity }
