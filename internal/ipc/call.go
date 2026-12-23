package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
)

// ErrCallFailed means the host answered with an error object.
type ErrCallFailed struct {
	Method string
	Err    *Error
}

func (e *ErrCallFailed) Error() string {
	return fmt.Sprintf("ipc: %s отклонён хостом: %s (код %d)", e.Method, e.Err.Message, e.Err.Code)
}

// caller keeps the calls that are waiting for a reply.
//
// It lives as its own type inside the dispatcher because it has its own
// reason to change: matching replies to requests is unrelated to both routing
// of incoming calls and framing.
type caller struct {
	nextID  atomic.Uint64
	mu      sync.Mutex
	pending map[string]chan *incoming
}

func newCaller() *caller {
	return &caller{pending: make(map[string]chan *incoming)}
}

func (c *caller) register() (string, chan *incoming) {
	id := strconv.FormatUint(c.nextID.Add(1), 10)
	ch := make(chan *incoming, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	return id, ch
}

func (c *caller) forget(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// deliver hands the reply to whoever is waiting. It reports whether the
// addressee was found: a reply to an unknown id means we either already gave
// up on a timeout or we match wrongly — both worth seeing in the log, not
// swallowing.
func (c *caller) deliver(msg *incoming) bool {
	id := string(msg.ID)
	c.mu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}
	ch <- msg
	return true
}

// Call performs a synchronous call to the host.
//
// The timeout is set by the caller's context rather than baked in here:
// methods have different ones (channel.open — 10 s, the rest — 5 s), and a
// baked-in value would have to be either too small or too large for everyone
// at once.
//
// result may be nil when no reply is needed.
func (d *Dispatcher) Call(ctx context.Context, method string, params any, result any) error {
	id, ch := d.caller.register()
	defer d.caller.forget(id)

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("ipc: параметры %s: %w", method, err)
		}
		rawParams = b
	}
	body, err := json.Marshal(Request{
		JSONRPC: jsonRPCVersion,
		ID:      json.RawMessage(id),
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return fmt.Errorf("ipc: сборка %s: %w", method, err)
	}

	d.mu.Lock()
	err = WriteFrame(d.w, Frame{Kind: KindJSONRPC, ChannelID: 0, Payload: body})
	d.mu.Unlock()
	if err != nil {
		return fmt.Errorf("ipc: отправка %s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("ipc: %s: %w", method, ctx.Err())
	case msg := <-ch:
		if msg.Error != nil {
			return &ErrCallFailed{Method: method, Err: msg.Error}
		}
		if result == nil {
			return nil
		}
		if len(msg.Result) == 0 {
			return errors.New("ipc: " + method + ": пустой результат")
		}
		if err := json.Unmarshal(msg.Result, result); err != nil {
			return fmt.Errorf("ipc: разбор результата %s: %w", method, err)
		}
		return nil
	}
}

// SendChannelFrame sends binary channel data.
//
// Credit is not managed here: transport.Conn does that, since it knows its
// own window. Mixing credit accounting with the write would mean keeping the
// same policy in two places.
func (d *Dispatcher) SendChannelFrame(channelID uint32, payload []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return WriteFrame(d.w, Frame{Kind: KindChannelData, ChannelID: channelID, Payload: payload})
}

// SendCreditFrame sends a credit update (kind=0x03).
//
// A separate method, not a flag on SendChannelFrame: the frame kind is part
// of the protocol, not a parameter. Confusing them costs one session: a
// credit sent as channel data arrives at the other end as eight bytes of
// garbage at the start of the stream — the browser closes the connection, the
// RDP server drops it as a violation.
func (d *Dispatcher) SendCreditFrame(channelID uint32, payload []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return WriteFrame(d.w, Frame{Kind: KindCredit, ChannelID: channelID, Payload: payload})
}
