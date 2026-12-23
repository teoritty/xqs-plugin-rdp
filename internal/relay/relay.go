// Package relay moves bytes between the browser and the RDP server after the
// handshake has ended.
//
// From this point the plugin does NOT parse the stream. This is the plugin's
// normative invariant: anything that would require understanding client RDP
// PDUs is a separate decision with a documented exception, not a line here.
package relay

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
)

// bufSize is the copy buffer size.
//
// Deliberately below the embed-stream frame ceiling (64 KiB): that way one
// copy portion never turns into two frames, and window behaviour stays
// predictable — one Read gives one Write gives one credit.
const bufSize = 32 << 10

// Window is what the relay can do with a credit window.
//
// An interface, not *transport.RecvWindow: the coupling is tested against a
// fake, where it is visible exactly when pressure is applied; with the real
// window that would have to be inferred from indirect signs.
type Window interface {
	Hold()
	Release()
	Held() bool
}

// Coupling ties two credit windows together.
//
// The idea: the pipe to the RDP server is regulated by the state of the pipe
// to the browser. The browser falls behind → we hold the grants on the
// channel to the server → the core pauses reading from TCP → the server
// slows down. Pressure reaches the source instead of piling up with us.
//
// This is the core of the relay design, not an optimization. Without the
// coupling a slow browser would run into the 120-second confirmation ceiling
// on the core side — that is, the user would see a screen frozen for two
// minutes instead of a smooth slowdown.
type Coupling struct {
	upstream Window // the window on the channel to the server: the one we hold

	mu   sync.Mutex
	held bool
}

func NewCoupling(upstream Window) *Coupling {
	return &Coupling{upstream: upstream}
}

// Pause holds upstream. Idempotent: the browser may report congestion many
// times, and each report must not add another hold — otherwise there would
// be no way to lift them all.
func (c *Coupling) Pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held {
		return
	}
	c.held = true
	c.upstream.Hold()
}

// Resume lifts the hold. Also idempotent, for the same reason.
func (c *Coupling) Resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.held {
		return
	}
	c.held = false
	c.upstream.Release()
}

// Paused reports the current state.
func (c *Coupling) Paused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}

// Pump moves bytes both ways until one of the sides ends.
//
// Returns the first error that is not a normal end of stream. Closing either
// side finishes both: half a live session is useless, and a goroutine left
// hanging would outlive the session itself.
func Pump(browser, server io.ReadWriteCloser) error {
	var wg sync.WaitGroup
	errs := make([]error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = copyStream(server, browser, "browser→server")
		// Close both sides: the second half is not needed without the first.
		_ = server.Close()
		_ = browser.Close()
	}()
	go func() {
		defer wg.Done()
		errs[1] = copyStream(browser, server, "server→browser")
		_ = browser.Close()
		_ = server.Close()
	}()
	wg.Wait()

	return errors.Join(errs[0], errs[1])
}

// copyStream is io.Copy with its own buffer and without turning the end of
// the stream into an error.
func copyStream(dst io.Writer, src io.Reader, name string) error {
	buf := make([]byte, bufSize)
	_, err := io.CopyBuffer(dst, src, buf)
	switch {
	case err == nil, errors.Is(err, io.EOF):
		slog.Debug("relay: поток закончился", "direction", name)
		return nil
	case errors.Is(err, io.ErrClosedPipe), errors.Is(err, net.ErrClosed):
		// The opposite direction already closed the connection — not a
		// failure.
		slog.Debug("relay: поток закрыт встречной стороной", "direction", name)
		return nil
	default:
		return err
	}
}
