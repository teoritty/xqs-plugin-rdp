package ipc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
)

// Handler serves one control-plane method. The returned error becomes the
// error object in the reply; for notifications both values are discarded.
type Handler func(Request) (any, *Error)

// ChannelSink receives everything that did not arrive on the control plane:
// channel data and credit updates.
type ChannelSink func(channelID uint32, kind byte, payload []byte)

// Dispatcher splits the incoming bus stream into the two planes and
// serializes outgoing writes.
type Dispatcher struct {
	// mu protects writing: stdout is shared by everyone, and frames must go
	// out whole, without interleaving.
	mu       sync.Mutex
	w        io.Writer
	handlers map[string]Handler
	sink     ChannelSink
	caller   *caller
}

func NewDispatcher(w io.Writer) *Dispatcher {
	return &Dispatcher{w: w, handlers: make(map[string]Handler), caller: newCaller()}
}

// Handle registers a method handler. Called before Serve, from one goroutine.
func (d *Dispatcher) Handle(method string, h Handler) { d.handlers[method] = h }

// OnChannel registers the receiver for binary frames.
func (d *Dispatcher) OnChannel(sink ChannelSink) { d.sink = sink }

// Serve reads frames until the end of the stream.
//
// Returns nil at a clean end of stream — that is a normal shutdown, the host
// closed stdio. Returns ErrProtocol on a violation: continuing after one is
// impossible, the core already considers us broken.
func (d *Dispatcher) Serve(r io.Reader) error {
	for {
		f, err := ReadFrame(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		// channelId decides the plane, not kind: otherwise a frame from
		// someone else's channel could invoke our method.
		if f.ChannelID == 0 && f.Kind == KindJSONRPC {
			d.serveRPC(f.Payload)
			continue
		}
		if d.sink != nil {
			d.sink(f.ChannelID, f.Kind, f.Payload)
		}
	}
}

// incoming is a control-plane message before we have decided what it is.
//
// In JSON-RPC 2.0 a request and a response differ by the presence of method,
// not by a separate marker. Parsing both into one type and deciding from it is
// the only way not to mistake the host's reply for a call to us.
type incoming struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

func (d *Dispatcher) serveRPC(payload []byte) {
	var msg incoming
	if err := json.Unmarshal(payload, &msg); err != nil {
		d.write(NewError(nil, CodeParse, "malformed JSON-RPC"))
		return
	}
	// No method — this is a reply to our call.
	if msg.Method == "" {
		if len(msg.ID) == 0 {
			slog.Warn("ipc: сообщение без method и без id — отброшено")
			return
		}
		if !d.caller.deliver(&msg) {
			// Either we already gave up on a timeout or we match wrongly.
			// Silently swallowing it would hide the second.
			slog.Warn("ipc: ответ на неизвестный вызов", "id", string(msg.ID))
		}
		return
	}

	req := Request{JSONRPC: msg.JSONRPC, ID: msg.ID, Method: msg.Method, Params: msg.Params}
	h, ok := d.handlers[req.Method]
	if !ok {
		// An unknown notification is normal: the host sends what it needs,
		// and silence is more correct than an error it never looks at.
		if !req.IsNotification() {
			d.write(NewError(req.ID, CodeMethodNotFound, "unknown method "+req.Method))
		}
		return
	}
	result, rpcErr := d.call(h, req)
	if req.IsNotification() {
		return
	}
	if rpcErr != nil {
		d.write(Response{ID: req.ID, Error: rpcErr})
		return
	}
	d.write(NewResult(req.ID, result))
}

// call isolates a handler panic: the process survives it, the core sees an
// ordinary RPC error instead of a crash and does not start crash-recovery.
func (d *Dispatcher) call(h Handler, req Request) (result any, rpcErr *Error) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("ipc: паника в обработчике", "method", req.Method, "panic", fmt.Sprint(rec))
			result, rpcErr = nil, &Error{Code: CodeInternal, Message: "internal error"}
		}
	}()
	return h(req)
}

func (d *Dispatcher) write(resp Response) {
	body, err := json.Marshal(resp)
	if err != nil {
		slog.Error("ipc: не удалось сериализовать ответ", "err", err.Error())
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := WriteFrame(d.w, Frame{Kind: KindJSONRPC, ChannelID: 0, Payload: body}); err != nil {
		slog.Error("ipc: не удалось записать ответ", "err", err.Error())
	}
}

// Notify sends a notification to the host. There will be no reply to it, and
// there must not be one.
func (d *Dispatcher) Notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	body, err := json.Marshal(Request{JSONRPC: jsonRPCVersion, Method: method, Params: raw})
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return WriteFrame(d.w, Frame{Kind: KindJSONRPC, ChannelID: 0, Payload: body})
}

// Handles reports whether a handler for the method is registered.
//
// Contract tests need it: a missing session method means -32601 on a message
// the host considers mandatory, and catching that at runtime costs more than
// checking it once.
func (d *Dispatcher) Handles(method string) bool {
	_, ok := d.handlers[method]
	return ok
}
