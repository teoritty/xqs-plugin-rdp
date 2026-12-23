// Package lifecycle holds the plugin's state machine: what the core calls
// before and after any useful work.
package lifecycle

import (
	"sync"

	"xqs-plugin-rdp/internal/ipc"
)

// pluginAPIVersion — the Plugin API version the plugin is written against.
// It matches requires.pluginApi in the manifest; a mismatch between the two
// is a build defect.
const pluginAPIVersion = "1.0.0"

// State — the state of the plugin process.
type State int

const (
	StateNew State = iota
	StateInitialized
	StateActive
	StateStopped
)

func (s State) String() string {
	switch s {
	case StateNew:
		return "new"
	case StateInitialized:
		return "initialized"
	case StateActive:
		return "active"
	case StateStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

// Manager serves the lifecycle methods and keeps the current state.
//
// It knows nothing about RDP or channels: its only concern is the order in
// which the core brings us up and takes us down.
type Manager struct {
	mu       sync.Mutex
	state    State
	done     chan struct{}
	doneOnce sync.Once
	handlers map[string]ipc.Handler
}

func NewManager() *Manager {
	m := &Manager{
		state: StateNew,
		done:  make(chan struct{}),
	}
	m.handlers = map[string]ipc.Handler{
		"initialize": m.initialize,
		"activate":   m.activate,
		"deactivate": m.deactivate,
		"shutdown":   m.shutdown,
		"ping":       m.ping,
	}
	return m
}

// Register hangs the lifecycle methods on the dispatcher.
func (m *Manager) Register(d *ipc.Dispatcher) {
	for method, h := range m.handlers {
		d.Handle(method, h)
	}
}

// HandlerFor hands out a method's handler directly. Needed by the
// composition root and by tests for which a dispatcher only gets in the way.
func (m *Manager) HandlerFor(method string) ipc.Handler { return m.handlers[method] }

func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Done closes exactly once, when the core has asked us to terminate.
func (m *Manager) Done() <-chan struct{} { return m.done }

func (m *Manager) initialize(ipc.Request) (any, *ipc.Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = StateInitialized
	return map[string]any{"pluginApi": pluginAPIVersion}, nil
}

func (m *Manager) activate(ipc.Request) (any, *ipc.Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// The core sets the order. Activate outside StateInitialized means we
	// misread the contract, and silently carrying on is the worst of the
	// options: a session would then run on top of an uninitialized process.
	if m.state != StateInitialized {
		return nil, &ipc.Error{
			Code:    ipc.CodeInvalidRequest,
			Message: "activate in state " + m.state.String() + ", expected initialized",
		}
	}
	m.state = StateActive
	return nil, nil
}

func (m *Manager) deactivate(ipc.Request) (any, *ipc.Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == StateActive {
		m.state = StateInitialized
	}
	return nil, nil
}

// shutdown is idempotent: the core may send it again, including while its
// own timeout is running, and the second call must be a no-op, not a panic
// on a closed channel. It is also legal without initialize — the process may
// be folded away before ever reaching initialization.
func (m *Manager) shutdown(ipc.Request) (any, *ipc.Error) {
	m.mu.Lock()
	m.state = StateStopped
	m.mu.Unlock()
	m.doneOnce.Do(func() { close(m.done) })
	return nil, nil
}

// ping answers in any state and changes nothing: it is a liveness check of
// the process, not part of the startup protocol.
func (m *Manager) ping(ipc.Request) (any, *ipc.Error) {
	return map[string]any{"ok": true}, nil
}

// APIVersion reports the Plugin API version the plugin is written against.
// The same value sits in the manifest's requires.pluginApi, and the
// composition root test watches that the two places do not drift apart.
func APIVersion() string { return pluginAPIVersion }
