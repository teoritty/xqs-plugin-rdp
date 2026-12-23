package transport_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"xqs-plugin-rdp/internal/transport"
)

// fakeHost stands in for the bus: it records calls and answers by a given rule.
type fakeHost struct {
	mu       sync.Mutex
	calls    []string
	params   []any
	frames   map[uint32][][]byte
	credits  map[uint32][][]byte
	openID   uint32
	callErr  error
	sendFail error
}

func newFakeHost(openID uint32) *fakeHost {
	return &fakeHost{
		frames:  make(map[uint32][][]byte),
		credits: make(map[uint32][][]byte),
		openID:  openID,
	}
}

func (h *fakeHost) Call(_ context.Context, method string, params, result any) error {
	h.mu.Lock()
	h.calls = append(h.calls, method)
	h.params = append(h.params, params)
	err, openID := h.callErr, h.openID
	h.mu.Unlock()

	if err != nil {
		return err
	}
	if method == "channel.open" && result != nil {
		raw, mErr := json.Marshal(map[string]uint32{"channelId": openID})
		if mErr != nil {
			return mErr
		}
		return json.Unmarshal(raw, result)
	}
	return nil
}

func (h *fakeHost) SendChannelFrame(channelID uint32, payload []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sendFail != nil {
		return h.sendFail
	}
	h.frames[channelID] = append(h.frames[channelID], append([]byte(nil), payload...))
	return nil
}

// SendCreditFrame is accounted SEPARATELY from data. Separate accounting is
// not pedantry here: exactly because an earlier version of the fake lumped
// them together, the "credit was granted" test passed while credit was
// leaving as channel data — and garbage reached both the browser and the RDP
// server.
func (h *fakeHost) SendCreditFrame(channelID uint32, payload []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sendFail != nil {
		return h.sendFail
	}
	h.credits[channelID] = append(h.credits[channelID], append([]byte(nil), payload...))
	return nil
}

func (h *fakeHost) sentOn(channelID uint32) [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([][]byte, len(h.frames[channelID]))
	copy(out, h.frames[channelID])
	return out
}

func (h *fakeHost) creditsOn(channelID uint32) [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([][]byte, len(h.credits[channelID]))
	copy(out, h.credits[channelID])
	return out
}

func (h *fakeHost) methods() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...)
}

func TestManagerOpenUsesPurposeLimits(t *testing.T) {
	cases := []struct {
		purpose  transport.Purpose
		maxFrame int
	}{
		// embed-stream is cut at 64 KiB, not at the shared megabyte: exceeding
		// here is a protocol violation, not backpressure.
		{transport.PurposeEmbedStream, 64 << 10},
		{transport.PurposeTCPRelay, 1 << 20},
	}
	for _, tc := range cases {
		t.Run(string(tc.purpose), func(t *testing.T) {
			h := newFakeHost(5)
			m := transport.NewManager(h)
			conn, err := m.Open(context.Background(), tc.purpose, "sess-1", "main")
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer conn.Close()

			// Write exactly one byte over the ceiling: it must go out as two frames.
			if _, err := conn.Write(make([]byte, tc.maxFrame+1)); err != nil {
				t.Fatalf("Write: %v", err)
			}
			frames := h.sentOn(5)
			if len(frames) != 2 {
				t.Fatalf("фреймов %d, ожидалось 2", len(frames))
			}
			if len(frames[0]) != tc.maxFrame {
				t.Fatalf("первый фрейм %d байт, ожидалось %d", len(frames[0]), tc.maxFrame)
			}
		})
	}
}

func TestManagerOpenSendsCorrectParams(t *testing.T) {
	h := newFakeHost(3)
	m := transport.NewManager(h)
	if _, err := m.Open(context.Background(), transport.PurposeTCPRelay, "sess-42", "main"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := h.methods(); len(got) != 1 || got[0] != "channel.open" {
		t.Fatalf("вызовы %v", got)
	}
	raw, err := json.Marshal(h.params[0])
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var p struct {
		Purpose         string `json:"purpose"`
		ParentSessionID string `json:"parentSessionId"`
		Hint            string `json:"hint"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if p.Purpose != "tcp-relay" || p.ParentSessionID != "sess-42" || p.Hint != "main" {
		t.Fatalf("параметры %+v", p)
	}
}

func TestManagerRejectsUnknownPurpose(t *testing.T) {
	m := transport.NewManager(newFakeHost(1))
	if _, err := m.Open(context.Background(), transport.Purpose("exec"), "s", ""); err == nil {
		t.Fatal("незаявленное назначение принято — хост отказал бы в рантайме")
	}
}

func TestManagerSurfacesOpenFailure(t *testing.T) {
	h := newFakeHost(1)
	h.callErr = errors.New("capability denied")
	m := transport.NewManager(h)
	if _, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", ""); err == nil {
		t.Fatal("отказ хоста проглочен")
	}
}

func TestManagerRoutesDataToConn(t *testing.T) {
	h := newFakeHost(11)
	m := transport.NewManager(h)
	conn, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer conn.Close()

	m.OnFrame(11, 0x02, []byte("payload"))
	buf := make([]byte, 16)
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(buf[:n]) != "payload" {
		t.Fatalf("прочитано %q", buf[:n])
	}
}

// A frame for a closed channel is a no-op, not an error: channel.close has a
// zero grace period, and crossing with one in flight is normal.
func TestManagerDropsFramesForUnknownChannel(t *testing.T) {
	m := transport.NewManager(newFakeHost(1))
	m.OnFrame(999, 0x02, []byte("nobody home"))
	m.OnFrame(999, 0x03, make([]byte, 8))
}

func TestManagerAppliesCredit(t *testing.T) {
	h := newFakeHost(7)
	m := transport.NewManager(h)
	conn, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer conn.Close()

	// The initial tcp-relay credit is 4 FRAMES, not 4 bytes: with a megabyte
	// ceiling a short write spends exactly one credit.
	for i := 0; i < 4; i++ {
		if _, err := conn.Write([]byte("x")); err != nil {
			t.Fatalf("Write #%d: %v", i, err)
		}
	}
	// The window is exhausted — the next write must wait for replenishment.
	credit := make([]byte, 8)
	binary.BigEndian.PutUint32(credit[0:4], 7)
	binary.BigEndian.PutUint32(credit[4:8], 4)

	done := make(chan error, 1)
	go func() {
		_, err := conn.Write([]byte("y"))
		done <- err
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("запись на исчерпанном окне не заблокировалась: %v", err)
	default:
	}
	m.OnFrame(7, 0x03, credit)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Write после пополнения: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("кредит не применился — запись не разблокировалась")
	}
}

// The channel id appears in both the header and the body of a credit frame.
// A mismatch means we misunderstood the format: applying credit "somewhere" is
// worse than not applying it at all.
func TestManagerIgnoresCreditAddressedElsewhere(t *testing.T) {
	h := newFakeHost(7)
	m := transport.NewManager(h)
	conn, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer conn.Close()

	credit := make([]byte, 8)
	binary.BigEndian.PutUint32(credit[0:4], 8) // the wrong channel
	binary.BigEndian.PutUint32(credit[4:8], 100)
	m.OnFrame(7, 0x03, credit)

	// Spend the initial 4 credits one frame each; the fifth write must hit the
	// deadline, not ride on someone else's credit.
	for i := 0; i < 4; i++ {
		if _, err := conn.Write([]byte("x")); err != nil {
			t.Fatalf("Write #%d: %v", i, err)
		}
	}
	if err := conn.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatalf("SetWriteDeadline: %v", err)
	}
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("чужой кредит применён к нашему окну")
	}
}

func TestManagerIgnoresMalformedCredit(t *testing.T) {
	h := newFakeHost(7)
	m := transport.NewManager(h)
	conn, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer conn.Close()
	m.OnFrame(7, 0x03, []byte{1, 2, 3})
	m.OnFrame(7, 0x09, []byte{1})
}

// Consumed frames must turn into credit that goes to the host as a SEPARATE
// frame kind (kind=0x03), not as channel data.
//
// An earlier version of this test asserted that the grant went through
// SendChannelFrame — i.e. it enshrined the defect as expected behavior. It
// only surfaced on a live rig: eight bytes of credit arrived at the browser
// and at the RDP server as stream content, and both ends dropped the
// connection.
func TestManagerGrantsCreditAsCreditFrameNotData(t *testing.T) {
	h := newFakeHost(4)
	m := transport.NewManager(h)
	conn, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer conn.Close()

	m.OnFrame(4, 0x02, []byte("abc"))
	buf := make([]byte, 8)
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("Read: %v", err)
	}

	if data := h.sentOn(4); len(data) != 0 {
		t.Fatalf("кредит ушёл как данные канала: % x", data)
	}
	credits := h.creditsOn(4)
	if len(credits) != 1 {
		t.Fatalf("кредитных фреймов %d, ожидался 1", len(credits))
	}
	if len(credits[0]) != 8 {
		t.Fatalf("кредитный фрейм %d байт, ожидалось 8", len(credits[0]))
	}
	if got := binary.BigEndian.Uint32(credits[0][0:4]); got != 4 {
		t.Fatalf("кредит адресован каналу %d", got)
	}
	if got := binary.BigEndian.Uint32(credits[0][4:8]); got != 1 {
		t.Fatalf("выдано %d кредитов, ожидался 1", got)
	}
}

func TestManagerCloseIsIdempotentAndNotifiesOnce(t *testing.T) {
	h := newFakeHost(2)
	m := transport.NewManager(h)
	if _, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", ""); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := m.Close(context.Background(), 2, "done"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := m.Close(context.Background(), 2, "done"); err != nil {
		t.Fatalf("повторный Close: %v", err)
	}
	methods := h.methods()
	closes := 0
	for _, mth := range methods {
		if mth == "channel.close" {
			closes++
		}
	}
	if closes != 1 {
		t.Fatalf("channel.close отправлен %d раз, ожидался 1", closes)
	}
}

// A host-initiated close must not spawn a return close: otherwise we would
// answer the host with its own message.
func TestManagerRemoteCloseDoesNotCallHost(t *testing.T) {
	h := newFakeHost(6)
	m := transport.NewManager(h)
	if _, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", ""); err != nil {
		t.Fatalf("Open: %v", err)
	}
	m.OnRemoteClose(6)
	for _, mth := range h.methods() {
		if mth == "channel.close" {
			t.Fatal("на закрытие хостом отправлено встречное channel.close")
		}
	}
}

// On session teardown the core closes channels synchronously BEFORE removing
// the session object, so it can no longer be called — only close locally.
func TestManagerCloseAllIsLocalOnly(t *testing.T) {
	h := newFakeHost(1)
	m := transport.NewManager(h)
	conn, err := m.Open(context.Background(), transport.PurposeTCPRelay, "s", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	m.CloseAll()
	for _, mth := range h.methods() {
		if mth == "channel.close" {
			t.Fatal("CloseAll обратился к хосту")
		}
	}
	if _, err := conn.Read(make([]byte, 4)); err == nil {
		t.Fatal("соединение осталось живым после CloseAll")
	}
}
