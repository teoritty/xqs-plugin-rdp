package transport

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"sync"
)

// Purpose is the closed enumeration of channel purposes that the host
// validates. Declaring them as bare strings at the call site would mean
// getting a capability refusal from a typo, and at runtime.
type Purpose string

const (
	PurposeEmbedStream Purpose = "embed-stream"
	PurposeTCPRelay    Purpose = "tcp-relay"
)

// Window sizes and frame ceilings per purpose (the core's plugin API docs).
//
// They differ deliberately: embed-stream is sized for a frame buffer, so its
// window is wider while its frame is two-to-sixteen times smaller — credit is
// counted in frames, and eight frames of a megabyte each would park 8 MB in
// the host's memory per channel.
const (
	creditEmbedStream   = 8
	creditTCPRelay      = 4
	maxFrameEmbedStream = 64 << 10
	maxFrameTCPRelay    = 1 << 20
)

func purposeLimits(p Purpose) (credit, maxFrame int, ok bool) {
	switch p {
	case PurposeEmbedStream:
		return creditEmbedStream, maxFrameEmbedStream, true
	case PurposeTCPRelay:
		return creditTCPRelay, maxFrameTCPRelay, true
	default:
		return 0, 0, false
	}
}

// Host is what transport requires from the bus.
//
// An interface, not *ipc.Dispatcher: it keeps transport independent of IPC
// and lets channel opening be checked against a fake. It is also the seam
// where it becomes visible that transport does exactly two things — call the
// host and ship bytes.
type Host interface {
	Call(ctx context.Context, method string, params, result any) error
	// SendChannelFrame sends channel data (kind=0x02).
	SendChannelFrame(channelID uint32, payload []byte) error
	// SendCreditFrame sends a credit update (kind=0x03).
	//
	// A separate method on purpose: confusing the frame kinds means sending
	// credit as data, and the other end gets eight bytes of garbage at the
	// head of its stream instead of a control message.
	SendCreditFrame(channelID uint32, payload []byte) error
}

// Manager opens channels and routes inbound frames to them.
type Manager struct {
	host Host

	mu      sync.RWMutex
	conns   map[uint32]*Conn
	windows map[uint32]*SendWindow
}

func NewManager(host Host) *Manager {
	return &Manager{
		host:    host,
		conns:   make(map[uint32]*Conn),
		windows: make(map[uint32]*SendWindow),
	}
}

type openParams struct {
	Purpose         string `json:"purpose"`
	ParentSessionID string `json:"parentSessionId"`
	Hint            string `json:"hint,omitempty"`
}

type openResult struct {
	ChannelID uint32 `json:"channelId"`
}

// Open opens a channel and returns a connection ready for use.
//
// The context sets the timeout: channel.open gets 10 s, not the standard 5 —
// the host is dialing the target during that time. It must not be set here,
// because the caller is entitled to its own, shorter deadline.
func (m *Manager) Open(ctx context.Context, purpose Purpose, sessionID, hint string) (*Conn, error) {
	credit, maxFrame, ok := purposeLimits(purpose)
	if !ok {
		return nil, fmt.Errorf("transport: неизвестное назначение канала %q", purpose)
	}

	var res openResult
	err := m.host.Call(ctx, "channel.open", openParams{
		Purpose:         string(purpose),
		ParentSessionID: sessionID,
		Hint:            hint,
	}, &res)
	if err != nil {
		return nil, fmt.Errorf("transport: открытие канала %s: %w", purpose, err)
	}

	sendWin := NewSendWindow(credit)
	id := res.ChannelID
	recvWin := NewRecvWindow(credit, func(n int) { m.grant(id, n) })
	conn := NewConn(id, Addr{Purpose: string(purpose), ChannelID: id}, m.host, sendWin, recvWin, maxFrame, credit)

	m.mu.Lock()
	m.conns[id] = conn
	m.windows[id] = sendWin
	m.mu.Unlock()

	return conn, nil
}

// OnFrame receives everything that arrived off the control plane.
//
// Hooked up to ipc.Dispatcher.OnChannel in the composition root.
func (m *Manager) OnFrame(channelID uint32, kind byte, payload []byte) {
	switch kind {
	case kindChannelData:
		m.deliver(channelID, payload)
	case kindCredit:
		m.applyCredit(channelID, payload)
	default:
		// An unknown kind is a violation, but the core is the one reacting to
		// it: it would already have closed stdio if the frame were malformed.
		// All that is left for us is not to pretend we understood it.
		slog.Warn("transport: фрейм неизвестного вида", "channelId", channelID, "kind", kind)
	}
}

func (m *Manager) deliver(channelID uint32, payload []byte) {
	m.mu.RLock()
	conn := m.conns[channelID]
	m.mu.RUnlock()
	if conn == nil {
		// The channel is already closed: after channel.close both sides drop
		// its frames as no-ops, not as errors.
		return
	}
	if err := conn.Deliver(payload); err != nil {
		slog.Debug("transport: фрейм отброшен", "channelId", channelID, "err", err.Error())
	}
}

// applyCredit parses a credit update: [4B channelId][4B credit].
func (m *Manager) applyCredit(channelID uint32, payload []byte) {
	if len(payload) != 8 {
		slog.Warn("transport: кредитный фрейм неверной длины", "channelId", channelID, "len", len(payload))
		return
	}
	inner := binary.BigEndian.Uint32(payload[0:4])
	credit := binary.BigEndian.Uint32(payload[4:8])
	// The id appears both in the header and in the body. A mismatch means we
	// misunderstood the format — and silently picking one of the two is worse
	// than saying so.
	if inner != channelID {
		slog.Warn("transport: кредит адресован другому каналу",
			"headerChannelId", channelID, "payloadChannelId", inner)
		return
	}

	m.mu.RLock()
	win := m.windows[channelID]
	m.mu.RUnlock()
	if win == nil {
		return
	}
	win.Grant(int(credit))
}

// grant sends a credit update to the host.
func (m *Manager) grant(channelID uint32, n int) {
	payload := make([]byte, 8)
	binary.BigEndian.PutUint32(payload[0:4], channelID)
	binary.BigEndian.PutUint32(payload[4:8], uint32(n))
	if err := m.host.SendCreditFrame(channelID, payload); err != nil {
		slog.Warn("transport: не удалось выдать кредит", "channelId", channelID, "err", err.Error())
	}
}

type closeParams struct {
	ChannelID uint32 `json:"channelId"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
}

// Close closes a channel and notifies the host.
//
// Idempotent: the core closes channels itself when tearing a session down,
// and a second call is normal, not an error.
func (m *Manager) Close(ctx context.Context, channelID uint32, reason string) error {
	m.mu.Lock()
	conn := m.conns[channelID]
	delete(m.conns, channelID)
	delete(m.windows, channelID)
	m.mu.Unlock()

	if conn == nil {
		return nil
	}
	_ = conn.Close()
	return m.host.Call(ctx, "channel.close", closeParams{ChannelID: channelID, Reason: reason}, nil)
}

// OnRemoteClose handles a channel.close that arrived from the host.
//
// Separate from Close: there is no need to notify the host here — it is the
// initiator — and mixing the two paths up would mean sending the host a close
// in response to its own close.
func (m *Manager) OnRemoteClose(channelID uint32) {
	m.mu.Lock()
	conn := m.conns[channelID]
	delete(m.conns, channelID)
	delete(m.windows, channelID)
	m.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
}

// CloseAll closes everything locally, without calling the host.
//
// Needed on session teardown: the core closes channels synchronously BEFORE
// removing the session object, and we cannot count on having time to tell it
// anything else.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	conns := make([]*Conn, 0, len(m.conns))
	for id, c := range m.conns {
		conns = append(conns, c)
		delete(m.conns, id)
		delete(m.windows, id)
	}
	m.mu.Unlock()

	for _, c := range conns {
		_ = c.Close()
	}
}

// Frame kinds are duplicated here as package constants so transport does not
// import ipc for two bytes: a dependency just for constants would cost more
// than it buys.
const (
	kindChannelData byte = 0x02
	kindCredit      byte = 0x03
)
