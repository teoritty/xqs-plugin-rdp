package transport

import (
	"sync"
	"time"
)

// deadline is an expiring time point that wakes up a blocked operation.
//
// A channel pipe has no socket to ask for a timeout, so deadlines have to be
// built ourselves. This is not a stub to satisfy an interface: crypto/tls sets
// deadlines seriously, and a "deadline that does nothing" would turn into a
// TLS handshake hung forever.
//
// The construction mirrors pipeDeadline in the standard library: a channel
// that closes when the deadline expires, plus a timer that closes it. Waiters
// select on it and on their data.
type deadline struct {
	mu     sync.Mutex
	timer  *time.Timer
	cancel chan struct{} // closed when the deadline expires
}

func newDeadline() *deadline {
	return &deadline{cancel: make(chan struct{})}
}

// set installs a deadline. The zero time clears it.
//
// net.Conn semantics require an already-expired deadline to keep failing
// operations until it is reinstalled: "un-sticking and carrying on" after a
// timeout is not what the caller that set the timeout expects.
func (d *deadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}

	// Reinstalling resurrects the channel: the old one may already be closed.
	select {
	case <-d.cancel:
		d.cancel = make(chan struct{})
	default:
	}

	if t.IsZero() {
		return
	}
	if dur := time.Until(t); dur > 0 {
		cancel := d.cancel
		d.timer = time.AfterFunc(dur, func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			select {
			case <-cancel:
			default:
				close(cancel)
			}
		})
		return
	}
	// A deadline in the past — operations must fail immediately, not "almost
	// immediately".
	close(d.cancel)
}

// wait returns the channel that closes when the deadline expires.
func (d *deadline) wait() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cancel
}

// expired reports whether the deadline is expired right now.
func (d *deadline) expired() bool {
	select {
	case <-d.wait():
		return true
	default:
		return false
	}
}

func (d *deadline) stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
}
