package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"xqs-plugin-rdp/internal/ipc"
	"xqs-plugin-rdp/internal/proxy"
	"xqs-plugin-rdp/internal/relay"
	"xqs-plugin-rdp/internal/transport"
)

// Host call timeouts. They differ because the calls do different things:
// channel.open waits for the dial to the target, the rest only for a queue
// write.
const (
	rpcTimeout         = 5 * time.Second
	channelOpenTimeout = 10 * time.Second
)

// tunnelID — the only tunnel we register.
//
// Not six as plugin-api.md suggests for RDP: RDP virtual channels are
// multiplexed inside the protocol itself, so outward this is one connection.
const tunnelID = "main"

// Host — what a session needs from the bus.
type Host interface {
	Call(ctx context.Context, method string, params, result any) error
	Notify(method string, params any) error
}

// Channels — what a session needs from the transport.
type Channels interface {
	Open(ctx context.Context, purpose transport.Purpose, sessionID, hint string) (*transport.Conn, error)
	CloseAll()
}

// Manager drives one session: under isolation per-session the process serves
// exactly that session.
type Manager struct {
	host     Host
	channels Channels

	mu       sync.Mutex
	active   *active
	coupling *relay.Coupling
}

type active struct {
	id     string
	cancel context.CancelFunc
	done   chan struct{}
}

func NewManager(host Host, channels Channels) *Manager {
	return &Manager{host: host, channels: channels}
}

// Register hangs the session handlers on the dispatcher.
func (m *Manager) Register(d *ipc.Dispatcher) {
	d.Handle("session.connect", m.onConnect)
	d.Handle("session.disconnect", m.onDisconnect)
	d.Handle("session.tunnelBackpressure", m.onBackpressure)
	d.Handle("session.tunnelResume", m.onResume)
	d.Handle("session.embedActivity", m.onEmbedActivity)
	d.Handle("session.embedViewport", m.onEmbedViewport)
}

// onConnect answers IMMEDIATELY and moves all the work into a goroutine.
//
// This is not an optimization: session.connect is a synchronous RPC with a
// 5-second timeout, and the dial, TLS and three NTLM messages easily exceed
// it. Answering only after the work would guarantee missing the deadline.
func (m *Manager) onConnect(req ipc.Request) (any, *ipc.Error) {
	parsed, err := parseConnect(req.Params)
	if err != nil {
		return nil, &ipc.Error{Code: ipc.CodeInvalidParams, Message: err.Error()}
	}

	ctx, cancel := context.WithCancel(context.Background())
	a := &active{id: parsed.sessionID, cancel: cancel, done: make(chan struct{})}

	m.mu.Lock()
	if m.active != nil {
		// Crash-recovery sends session.connect again. Old state is not reused:
		// the token is revoked, the channels are closed, and pretending any of
		// it is still alive is a direct path to a ghost session.
		m.mu.Unlock()
		m.teardown()
		m.mu.Lock()
	}
	m.active = a
	m.mu.Unlock()

	go m.run(ctx, a, parsed)
	return map[string]bool{"accepted": true}, nil
}

// run carries the whole connection through. Anything that returns an error
// here reaches the user through updateState — otherwise the tab would stay
// in connecting forever.
func (m *Manager) run(ctx context.Context, a *active, parsed request) {
	defer close(a.done)
	// The password survives no exit path out of this function.
	defer zeroCredentials(&parsed.target.Credentials)
	defer func() {
		if rec := recover(); rec != nil {
			// A panic in a goroutine is not visible to the core as a
			// session error: without this the tab would hang in
			// connecting forever.
			slog.Error("session: паника при подключении", "panic", fmt.Sprint(rec))
			m.fail(a.id, errors.New("внутренняя ошибка плагина"))
		}
	}()

	if err := m.connect(ctx, a, parsed); err != nil {
		if ctx.Err() != nil {
			// The user closed the session — this is not a failure.
			slog.Debug("session: подключение отменено", "sessionId", a.id)
			return
		}
		if errors.Is(err, proxy.ErrPeerNotTrusted) {
			// The core has already asked the user and moved the session
			// into awaiting-decision state. Reporting an error here would
			// overwrite the asked question with a "failed" answer — and
			// the question would leave the screen before it was answered.
			slog.Info("session: ждём решения пользователя о доверии", "sessionId", a.id)
			return
		}
		slog.Error("session: подключение не удалось", "sessionId", a.id, "err", err.Error())
		m.fail(a.id, err)
		return
	}
}

func (m *Manager) connect(ctx context.Context, a *active, parsed request) error {
	// 1. Embed registration. Mandatory and first: the token is minted
	// here, and on crash-recovery it is new — the old one is revoked.
	if err := m.registerEmbed(ctx, a.id); err != nil {
		return err
	}

	// 2. Channel to the browser. hint — the tunnel identifier.
	browser, err := m.openChannel(ctx, transport.PurposeEmbedStream, a.id, tunnelID)
	if err != nil {
		return err
	}
	// 3. Channel to the server. hint — "host:port"; the host dials, not us.
	server, err := m.openChannel(ctx, transport.PurposeTCPRelay, a.id, parsed.target.Address)
	if err != nil {
		return err
	}

	// 4. The handshake. The password lives here and only here.
	//
	// The trust check is substituted here, not at parameter parsing: it
	// talks to the core, so it needs the bus and the session ID.
	parsed.target.VerifyPeer = func(vctx context.Context, material []byte) (bool, error) {
		return m.verifyPeer(vctx, a.id, parsed.target.Address, material)
	}
	serverTLS, err := proxy.Handshake(ctx, browser, server, parsed.target)
	if err != nil {
		// The browser must be told that things failed: otherwise it waits
		// for an answer that will never come, and the user sees a blank
		// screen instead of a reason.
		proxy.ReportError(browser)
		return err
	}

	// 5. Done. From this point the stream is not parsed.
	if err := m.updateState(ctx, a.id, "ready", ""); err != nil {
		return err
	}

	m.mu.Lock()
	m.coupling = relay.NewCoupling(server.RecvWindow())
	m.mu.Unlock()

	if err := relay.Pump(browser, serverTLS); err != nil {
		return err
	}
	// The stream ended normally: the server closed the connection or the
	// user left.
	m.disconnected(a.id)
	return nil
}

type registerEmbedParams struct {
	SessionID string   `json:"sessionId"`
	UIEntry   string   `json:"uiEntry"`
	TunnelIDs []string `json:"tunnelIds"`
}

func (m *Manager) registerEmbed(ctx context.Context, sessionID string) error {
	// We do not need the result (token and URL): the host hands them to the
	// frontend itself, and the page derives the tunnel address from its own
	// location.
	err := m.call(ctx, rpcTimeout, "session.registerEmbed", registerEmbedParams{
		SessionID: sessionID,
		UIEntry:   "ui/rdp.html",
		TunnelIDs: []string{tunnelID},
	})
	if err != nil {
		return fmt.Errorf("session: registerEmbed: %w", err)
	}
	return nil
}

type updateStateParams struct {
	SessionID string `json:"sessionId"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
}

func (m *Manager) updateState(ctx context.Context, sessionID, state, errText string) error {
	err := m.call(ctx, rpcTimeout, "session.updateState", updateStateParams{
		SessionID: sessionID,
		State:     state,
		Error:     errText,
	})
	if err != nil {
		return fmt.Errorf("session: updateState(%s): %w", state, err)
	}
	return nil
}

// fail reports the reason to the user. The context here is our own: the one
// the connection had is already cancelled, but it still has to be said.
func (m *Manager) fail(sessionID string, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	if err := m.updateState(ctx, sessionID, "error", cause.Error()); err != nil {
		slog.Error("session: не удалось сообщить об ошибке", "err", err.Error())
	}
}

func (m *Manager) disconnected(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	if err := m.updateState(ctx, sessionID, "disconnected", ""); err != nil {
		slog.Debug("session: не удалось сообщить о завершении", "err", err.Error())
	}
}

func (m *Manager) onDisconnect(ipc.Request) (any, *ipc.Error) {
	m.teardown()
	return nil, nil
}

// teardown folds the session away. Idempotent: the core closes the channels
// itself, and arriving here twice is normal.
func (m *Manager) teardown() {
	m.mu.Lock()
	a := m.active
	m.active = nil
	m.coupling = nil
	m.mu.Unlock()

	if a == nil {
		return
	}
	a.cancel()
	m.channels.CloseAll()
	select {
	case <-a.done:
	case <-time.After(2 * time.Second):
		slog.Warn("session: подключение не завершилось вовремя", "sessionId", a.id)
	}
}

// Backpressure from the browser sets the window coupling in motion: we stop
// issuing credits to the server channel, and the pressure reaches the
// server itself.
func (m *Manager) onBackpressure(ipc.Request) (any, *ipc.Error) {
	m.mu.Lock()
	c := m.coupling
	m.mu.Unlock()
	if c != nil {
		c.Pause()
	}
	return nil, nil
}

func (m *Manager) onResume(ipc.Request) (any, *ipc.Error) {
	m.mu.Lock()
	c := m.coupling
	m.mu.Unlock()
	if c != nil {
		c.Resume()
	}
	return nil, nil
}

// Losing focus does NOT tear the connection down — this is a direct
// requirement of the core's documentation. The page itself pauses drawing on
// embed.suspend from the host.
func (m *Manager) onEmbedActivity(ipc.Request) (any, *ipc.Error) { return nil, nil }

// The page gets the viewport size from the host directly over postMessage
// and calls resize on the client itself. There is nothing to duplicate here:
// past the cutoff point the plugin does not parse the stream.
func (m *Manager) onEmbedViewport(ipc.Request) (any, *ipc.Error) { return nil, nil }

// Done allows waiting for the session to finish. Needed by the composition
// root.
func (m *Manager) Done() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil {
		return nil
	}
	return m.active.done
}

// call — a synchronous host call with its own deadline.
//
// The wrapper exists for the defer cancel: handing out contexts with a
// deadline but no cancel means accumulating timers per session, and
// forgetting cancel at one of five call sites is a matter of time.
func (m *Manager) openChannel(parent context.Context, purpose transport.Purpose, sessionID, hint string) (*transport.Conn, error) {
	ctx, cancel := context.WithTimeout(parent, channelOpenTimeout)
	defer cancel()
	return m.channels.Open(ctx, purpose, sessionID, hint)
}

func (m *Manager) call(parent context.Context, d time.Duration, method string, params any) error {
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	return m.host.Call(ctx, method, params, nil)
}
