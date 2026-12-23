package transport

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// FrameSender sends one channel data frame.
//
// A port, not a direct dependency on ipc: it lets Conn be checked against a
// fake, without the bus and without the host — and on top of Conn works
// crypto/tls, which needs a real net.Conn, not a stub.
//
// CONTRACT: the payload is valid only for the duration of the call. The
// sender must write it synchronously or copy it itself. This is written here
// because on the other side of the contract is the hot path: a copy per frame
// cost 32 KB of garbage per frame and a noticeable stall during bursts.
type FrameSender interface {
	SendChannelFrame(channelID uint32, payload []byte) error
}

// Conn is a full net.Conn over a core binary channel.
//
// The full interface was not taken for form's sake: tls.Client accepts a
// net.Conn wholesale, deadlines and addresses included, and narrowing the
// port to Read/Write/Close would have meant guaranteeing a rewrite from
// underneath at the TLS stage.
type Conn struct {
	channelID uint32
	addr      Addr
	send      FrameSender
	sendWin   *SendWindow
	recvWin   *RecvWindow
	maxFrame  int

	inbox  chan []byte
	remain []byte // unread tail of the last frame

	readDL  *deadline
	writeDL *deadline

	closeOnce sync.Once
	closed    chan struct{}

	// cancelWrites interrupts a credit wait on close.
	cancelWrites context.CancelFunc
	writeCtx     context.Context
}

var _ net.Conn = (*Conn)(nil)

// NewConn creates a connection over a channel.
//
// maxFrame is the ceiling of a SINGLE frame for this channel's purpose:
// 64 KiB for embed-stream, 1 MiB for tcp-relay. Cutting is our job: exceeding
// it is not backpressure but a protocol violation, and the core kills the
// process for it.
func NewConn(channelID uint32, addr Addr, send FrameSender, sendWin *SendWindow, recvWin *RecvWindow, maxFrame, inboxDepth int) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	return &Conn{
		channelID:    channelID,
		addr:         addr,
		send:         send,
		sendWin:      sendWin,
		recvWin:      recvWin,
		maxFrame:     maxFrame,
		inbox:        make(chan []byte, inboxDepth),
		readDL:       newDeadline(),
		writeDL:      newDeadline(),
		closed:       make(chan struct{}),
		writeCtx:     ctx,
		cancelWrites: cancel,
	}
}

// Deliver puts a frame received from the host into the read queue.
//
// Called from the dispatcher loop. It blocks if the reader fell behind: that
// is backpressure. Buffering "just in case" is not allowed — an unbounded
// queue is exactly what the credit window exists to eliminate.
func (c *Conn) Deliver(payload []byte) error {
	select {
	case <-c.closed:
		return ErrClosed
	case c.inbox <- payload:
		return nil
	}
}

func (c *Conn) Read(b []byte) (int, error) {
	if len(c.remain) > 0 {
		n := copy(b, c.remain)
		c.remain = c.remain[n:]
		if len(c.remain) == 0 {
			// The frame is fully read — window space is free, we may confirm.
			c.recvWin.Consumed(1)
		}
		return n, nil
	}

	if c.readDL.expired() {
		return 0, c.opError("read", os.ErrDeadlineExceeded)
	}

	select {
	case <-c.closed:
		return 0, c.opError("read", net.ErrClosed)
	case <-c.readDL.wait():
		return 0, c.opError("read", os.ErrDeadlineExceeded)
	case frame, ok := <-c.inbox:
		if !ok {
			return 0, io.EOF
		}
		n := copy(b, frame)
		if n < len(frame) {
			c.remain = frame[n:]
			return n, nil
		}
		c.recvWin.Consumed(1)
		return n, nil
	}
}

func (c *Conn) Write(b []byte) (int, error) {
	if c.writeDL.expired() {
		return 0, c.opError("write", os.ErrDeadlineExceeded)
	}
	select {
	case <-c.closed:
		return 0, c.opError("write", net.ErrClosed)
	default:
	}

	written := 0
	for written < len(b) {
		end := written + c.maxFrame
		if end > len(b) {
			end = len(b)
		}
		chunk := b[written:end]

		if err := c.acquireWriteCredit(); err != nil {
			return written, err
		}
		// No copy: per the FrameSender contract the frame goes out
		// synchronously, and until Write returns our caller does not touch
		// their buffer.
		if err := c.send.SendChannelFrame(c.channelID, chunk); err != nil {
			return written, c.opError("write", err)
		}
		written = end
	}
	return written, nil
}

// acquireWriteCredit waits for credit while honoring the write deadline and
// close.
//
// The fast path is kept separate from the slow one deliberately. With a live
// session credit is almost always available, and the slow path per frame
// would spin up a context, a watchdog goroutine and a channel. Deadlines are
// not lost either: if credit is not available immediately we fall into the
// full path where the deadline is honored — and Write already checked an
// expired deadline at the entrance.
func (c *Conn) acquireWriteCredit() error {
	if c.sendWin.TryAcquire() {
		return nil
	}

	ctx, cancel := context.WithCancel(c.writeCtx)
	defer cancel()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-c.writeDL.wait():
			cancel()
		case <-done:
		}
	}()

	if err := c.sendWin.Acquire(ctx); err != nil {
		switch {
		case c.writeDL.expired():
			return c.opError("write", os.ErrDeadlineExceeded)
		case errors.Is(err, ErrClosed) || errors.Is(err, context.Canceled):
			return c.opError("write", net.ErrClosed)
		default:
			return c.opError("write", err)
		}
	}
	return nil
}

func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.cancelWrites()
		c.sendWin.Close()
		c.readDL.stop()
		c.writeDL.stop()
	})
	return nil
}

func (c *Conn) LocalAddr() net.Addr  { return c.addr }
func (c *Conn) RemoteAddr() net.Addr { return c.addr }

func (c *Conn) SetDeadline(t time.Time) error {
	c.readDL.set(t)
	c.writeDL.set(t)
	return nil
}

func (c *Conn) SetReadDeadline(t time.Time) error {
	c.readDL.set(t)
	return nil
}

func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.writeDL.set(t)
	return nil
}

// opError wraps an error into *net.OpError — what callers expect from
// net.Conn. crypto/tls and ordinary code check timeouts via
// errors.Is(err, os.ErrDeadlineExceeded) and net.Error.Timeout(), and a bare
// error would fail those checks.
func (c *Conn) opError(op string, err error) error {
	return &net.OpError{Op: op, Net: c.addr.Network(), Addr: c.addr, Err: err}
}

// RecvWindow returns the channel's receive window.
//
// Needed by the window coupling: to slow the RDP server down it holds the
// grants of exactly this window. The object itself is returned, not a copy of
// the state — the hold must act on the window that actually issues grants.
func (c *Conn) RecvWindow() *RecvWindow { return c.recvWin }
