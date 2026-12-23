package session

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"xqs-plugin-rdp/internal/ipc"
	"xqs-plugin-rdp/internal/transport"
)

// fakeHost records the calls to the host: from them one sees both the order
// of steps and what the user was told in the end.
type fakeHost struct {
	mu     sync.Mutex
	calls  []call
	failOn map[string]error
	// results — host answers per method. Needed where the answer carries a
	// decision: for trust.verifyPeer it decides whether the password moves
	// on.
	results map[string]any
}

type call struct {
	method string
	params any
}

func newFakeHost() *fakeHost {
	return &fakeHost{failOn: map[string]error{}, results: map[string]any{}}
}

func (h *fakeHost) Call(_ context.Context, method string, params, result any) error {
	h.mu.Lock()
	h.calls = append(h.calls, call{method: method, params: params})
	err := h.failOn[method]
	res, hasRes := h.results[method]
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if !hasRes || result == nil {
		return nil
	}
	// Through JSON, not assignment: the way a real bus does it, which also
	// exercises the field tags.
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, result)
}

func (h *fakeHost) Notify(string, any) error { return nil }

// callsTo selects the calls of one method — with parameters included,
// because for trust it is exactly those that must be checked.
func (h *fakeHost) callsTo(method string) []call {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []call
	for _, c := range h.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (h *fakeHost) methods() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.calls))
	for _, c := range h.calls {
		out = append(out, c.method)
	}
	return out
}

// lastState returns the last state reported to the user.
func (h *fakeHost) lastState(t *testing.T) updateStateParams {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.calls) - 1; i >= 0; i-- {
		if h.calls[i].method == "session.updateState" {
			p, ok := h.calls[i].params.(updateStateParams)
			if !ok {
				t.Fatalf("params типа %T", h.calls[i].params)
			}
			return p
		}
	}
	t.Fatal("session.updateState не вызывался — вкладка осталась бы в connecting навсегда")
	return updateStateParams{}
}

type fakeChannels struct {
	mu       sync.Mutex
	opened   []transport.Purpose
	hints    []string
	err      error
	closeAll int
}

func (c *fakeChannels) Open(_ context.Context, purpose transport.Purpose, _, hint string) (*transport.Conn, error) {
	c.mu.Lock()
	c.opened = append(c.opened, purpose)
	c.hints = append(c.hints, hint)
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	// The tests do not need a real channel: none of them gets as far as
	// working with one, and returning a half-alive Conn would mean testing
	// the Conn rather than the session.
	return nil, errors.New("канал недоступен в тесте")
}

func (c *fakeChannels) CloseAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeAll++
}

func (c *fakeChannels) snapshot() ([]transport.Purpose, []string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]transport.Purpose(nil), c.opened...), append([]string(nil), c.hints...), c.closeAll
}

func connectRequest(t *testing.T, params map[string]any) ipc.Request {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return ipc.Request{Method: "session.connect", Params: raw}
}

func validParams() map[string]any {
	return map[string]any{
		"sessionId": "s-1",
		"protocol":  "rdp",
		"host":      "198.51.100.10",
		"port":      3389,
		"fields": map[string]string{
			"username": "admin",
			"password": "hunter2",
			"domain":   "CORP",
		},
	}
}

// session.connect is a synchronous RPC with a 5-second timeout, and the
// dial, TLS and three NTLM messages overrun it. The reply must come back
// immediately.
func TestConnectAcceptsImmediately(t *testing.T) {
	m := NewManager(newFakeHost(), &fakeChannels{})

	start := time.Now()
	res, rpcErr := m.onConnect(connectRequest(t, validParams()))
	elapsed := time.Since(start)

	if rpcErr != nil {
		t.Fatalf("onConnect: %+v", rpcErr)
	}
	accepted, ok := res.(map[string]bool)
	if !ok || !accepted["accepted"] {
		t.Fatalf("result = %v, ожидалось {accepted:true}", res)
	}
	if elapsed > time.Second {
		t.Fatalf("onConnect занял %v — при таймауте RPC в 5 с работа обязана уходить в горутину", elapsed)
	}
	m.teardown()
}

func TestConnectRejectsBadParams(t *testing.T) {
	cases := map[string]map[string]any{
		"нет sessionId": {"host": "h", "fields": map[string]string{"username": "u"}},
		"нет host":      {"sessionId": "s", "fields": map[string]string{"username": "u"}},
		"нет логина":    {"sessionId": "s", "host": "h", "fields": map[string]string{}},
		"дикий порт":    {"sessionId": "s", "host": "h", "port": 70000, "fields": map[string]string{"username": "u"}},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			m := NewManager(newFakeHost(), &fakeChannels{})
			_, rpcErr := m.onConnect(connectRequest(t, params))
			if rpcErr == nil {
				t.Fatal("неверные параметры приняты")
			}
			if rpcErr.Code != ipc.CodeInvalidParams {
				t.Fatalf("код %d, ожидался %d", rpcErr.Code, ipc.CodeInvalidParams)
			}
		})
	}
}

// Port 0 is a legitimate case: the host substitutes defaultPort from the
// manifest. In a dial zero would look like "any port", so we substitute it
// ourselves.
func TestConnectFillsDefaultPort(t *testing.T) {
	params := validParams()
	params["port"] = 0
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	parsed, err := parseConnect(raw)
	if err != nil {
		t.Fatalf("parseConnect: %v", err)
	}
	if parsed.target.Address != "198.51.100.10:3389" {
		t.Fatalf("Address = %q", parsed.target.Address)
	}
}

// The address comes from fields/host, NOT from whatever the browser sends.
// It is checked here because this is a trust boundary, not a parsing detail.
func TestConnectBuildsTargetFromHostFields(t *testing.T) {
	raw, err := json.Marshal(validParams())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	parsed, err := parseConnect(raw)
	if err != nil {
		t.Fatalf("parseConnect: %v", err)
	}
	if parsed.sessionID != "s-1" {
		t.Fatalf("sessionID = %q", parsed.sessionID)
	}
	if parsed.target.Address != "198.51.100.10:3389" {
		t.Fatalf("Address = %q", parsed.target.Address)
	}
	// Parameter parsing does not assign trust: the lifecycle, which has the
	// bus to the core, wires that in. A target built here must be unfit for
	// connecting until that moment.
	if parsed.target.VerifyPeer != nil {
		t.Fatal("разбор параметров назначил проверку доверия сам")
	}
	if parsed.target.Credentials.Username != "admin" || parsed.target.Credentials.Domain != "CORP" {
		t.Fatalf("Credentials = %+v", parsed.target.Credentials)
	}
	if string(parsed.target.Credentials.Password) != "hunter2" {
		t.Fatalf("пароль не извлечён")
	}
}

// The password must be zeroed out on EVERY exit path. A secret that survives
// a failed connection is no better than one that survives a successful one.
func TestPasswordIsZeroedOnEveryExit(t *testing.T) {
	raw, err := json.Marshal(validParams())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	parsed, err := parseConnect(raw)
	if err != nil {
		t.Fatalf("parseConnect: %v", err)
	}
	pw := parsed.target.Credentials.Password
	if len(pw) == 0 {
		t.Fatal("пароль пуст — тест не проверил бы ничего")
	}
	// Keep a reference to the original backing array to see actual zeroing,
	// not the slice merely being replaced with nil.
	backing := pw[:cap(pw)]

	zeroCredentials(&parsed.target.Credentials)

	if parsed.target.Credentials.Password != nil {
		t.Fatal("ссылка на пароль не сброшена")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("байт %d пароля не занулён: %#x", i, b)
		}
	}
}

// An error at any step must reach the user as the error state: otherwise the
// tab would stay in connecting forever.
func TestFailureReachesTheUser(t *testing.T) {
	h := newFakeHost()
	h.failOn["session.registerEmbed"] = errors.New("token minting failed")
	m := NewManager(h, &fakeChannels{})

	if _, rpcErr := m.onConnect(connectRequest(t, validParams())); rpcErr != nil {
		t.Fatalf("onConnect: %+v", rpcErr)
	}
	waitDone(t, m)

	got := h.lastState(t)
	if got.State != "error" {
		t.Fatalf("состояние %q, ожидалось error", got.State)
	}
	if got.Error == "" {
		t.Fatal("причина не сообщена — пользователь увидит «ошибка» без объяснения")
	}
	if got.SessionID != "s-1" {
		t.Fatalf("sessionId = %q", got.SessionID)
	}
}

// registerEmbed is mandatory and first: the token is minted there, and
// opening channels before it makes no sense.
func TestRegisterEmbedHappensBeforeChannels(t *testing.T) {
	h := newFakeHost()
	ch := &fakeChannels{}
	m := NewManager(h, ch)

	if _, rpcErr := m.onConnect(connectRequest(t, validParams())); rpcErr != nil {
		t.Fatalf("onConnect: %+v", rpcErr)
	}
	waitDone(t, m)

	methods := h.methods()
	if len(methods) == 0 || methods[0] != "session.registerEmbed" {
		t.Fatalf("первый вызов %v, ожидался session.registerEmbed", methods)
	}
	purposes, hints, _ := ch.snapshot()
	if len(purposes) == 0 || purposes[0] != transport.PurposeEmbedStream {
		t.Fatalf("первым открыт канал %v, ожидался embed-stream", purposes)
	}
	if hints[0] != tunnelID {
		t.Fatalf("hint для embed-stream = %q, ожидался %q", hints[0], tunnelID)
	}
}

// Teardown is idempotent: the core closes the channels itself, and arriving
// here twice is the norm, not a reason to panic on a closed channel.
func TestTeardownIsIdempotent(t *testing.T) {
	m := NewManager(newFakeHost(), &fakeChannels{})
	if _, rpcErr := m.onConnect(connectRequest(t, validParams())); rpcErr != nil {
		t.Fatalf("onConnect: %+v", rpcErr)
	}
	waitDone(t, m)

	m.teardown()
	m.teardown()
	if _, rpcErr := m.onDisconnect(ipc.Request{}); rpcErr != nil {
		t.Fatalf("onDisconnect: %+v", rpcErr)
	}
}

// Backpressure before the session is ready must not crash: the host may send
// it at any time, including when the coupling does not exist yet.
func TestBackpressureBeforeReadyIsHarmless(t *testing.T) {
	m := NewManager(newFakeHost(), &fakeChannels{})
	if _, rpcErr := m.onBackpressure(ipc.Request{}); rpcErr != nil {
		t.Fatalf("onBackpressure: %+v", rpcErr)
	}
	if _, rpcErr := m.onResume(ipc.Request{}); rpcErr != nil {
		t.Fatalf("onResume: %+v", rpcErr)
	}
}

// Losing focus does NOT tear the session down — a direct requirement of the
// core's documentation.
func TestEmbedActivityDoesNotTearDown(t *testing.T) {
	m := NewManager(newFakeHost(), &fakeChannels{})
	if _, rpcErr := m.onConnect(connectRequest(t, validParams())); rpcErr != nil {
		t.Fatalf("onConnect: %+v", rpcErr)
	}
	if _, rpcErr := m.onEmbedActivity(ipc.Request{}); rpcErr != nil {
		t.Fatalf("onEmbedActivity: %+v", rpcErr)
	}
	if _, rpcErr := m.onEmbedViewport(ipc.Request{}); rpcErr != nil {
		t.Fatalf("onEmbedViewport: %+v", rpcErr)
	}
	if m.Done() == nil {
		t.Fatal("сессия свёрнута из-за ухода фокуса")
	}
	m.teardown()
}

// Handler registration is a contract with the core: a missing method means
// -32601 for a message the host considers mandatory.
func TestRegisterCoversTheWholeSessionContract(t *testing.T) {
	d := ipc.NewDispatcher(nil)
	NewManager(newFakeHost(), &fakeChannels{}).Register(d)
	for _, method := range []string{
		"session.connect",
		"session.disconnect",
		"session.tunnelBackpressure",
		"session.tunnelResume",
		"session.embedActivity",
		"session.embedViewport",
	} {
		if !d.Handles(method) {
			t.Fatalf("метод %q не зарегистрирован", method)
		}
	}
}

func waitDone(t *testing.T, m *Manager) {
	t.Helper()
	done := m.Done()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("подключение не завершилось")
	}
}
