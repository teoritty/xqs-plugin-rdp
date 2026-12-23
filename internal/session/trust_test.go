package session

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"xqs-plugin-rdp/internal/proxy"
)

// The core receives exactly what it expects: the session ID, the address and
// the material in base64. A mistake in any of the three means either a core
// refusal or trust recorded against the wrong node.
func TestVerifyPeerSendsWhatTheCoreExpects(t *testing.T) {
	host := newFakeHost()
	host.results["trust.verifyPeer"] = map[string]bool{"trusted": true}
	m := NewManager(host, &fakeChannels{})

	material := []byte{0x30, 0x59, 0x00, 0xFF}
	trusted, err := m.verifyPeer(context.Background(), "s-1", "10.0.0.5:3389", material)
	if err != nil {
		t.Fatalf("verifyPeer: %v", err)
	}
	if !trusted {
		t.Fatal("ответ ядра trusted:true не доехал")
	}

	calls := host.callsTo("trust.verifyPeer")
	if len(calls) != 1 {
		t.Fatalf("вызовов %d, ожидался 1", len(calls))
	}
	p, ok := calls[0].params.(verifyPeerParams)
	if !ok {
		t.Fatalf("параметры типа %T", calls[0].params)
	}
	if p.SessionID != "s-1" {
		t.Fatalf("sessionId = %q", p.SessionID)
	}
	if p.Subject != "10.0.0.5:3389" {
		t.Fatalf("subject = %q", p.Subject)
	}
	got, err := base64.StdEncoding.DecodeString(p.MaterialBase64)
	if err != nil {
		t.Fatalf("материал не декодируется: %v", err)
	}
	if string(got) != string(material) {
		t.Fatalf("материал искажён: % x", got)
	}
}

// A "not trusted" answer is not a call error. At that moment the core has
// already put the question to the user, and turning it into a failure would
// overwrite the question.
func TestVerifyPeerReportsRefusalWithoutError(t *testing.T) {
	host := newFakeHost()
	host.results["trust.verifyPeer"] = map[string]bool{"trusted": false}
	m := NewManager(host, &fakeChannels{})

	trusted, err := m.verifyPeer(context.Background(), "s-1", "h:3389", []byte{1})
	if err != nil {
		t.Fatalf("отказ выдан за ошибку: %v", err)
	}
	if trusted {
		t.Fatal("отказ прочитан как доверие")
	}
}

// A bus failure is not "trusted". The absence of an answer is no reason to
// answer on our own.
func TestVerifyPeerRefusesWhenTheCallFails(t *testing.T) {
	host := newFakeHost()
	boom := errors.New("шина недоступна")
	host.failOn["trust.verifyPeer"] = boom
	m := NewManager(host, &fakeChannels{})

	trusted, err := m.verifyPeer(context.Background(), "s-1", "h:3389", []byte{1})
	if trusted {
		t.Fatal("сбой вызова прочитан как доверие")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, ожидалась причина сбоя", err)
	}
}

// The core answered without a trusted field — we read that as "not
// trusted", not as trust by default.
func TestVerifyPeerTreatsAnEmptyAnswerAsRefusal(t *testing.T) {
	host := newFakeHost()
	host.results["trust.verifyPeer"] = map[string]any{}
	m := NewManager(host, &fakeChannels{})

	trusted, err := m.verifyPeer(context.Background(), "s-1", "h:3389", []byte{1})
	if err != nil {
		t.Fatalf("verifyPeer: %v", err)
	}
	if trusted {
		t.Fatal("ответ без поля trusted прочитан как доверие")
	}
}

// THE MOST IMPORTANT property of moving trust into the core: a refusal does
// not turn into a session error.
//
// By the moment of refusal the core has already shown the user the question
// and moved the session into awaiting-decision state. A session.updateState
// ("error") arriving right after would overwrite that state, and the
// question would leave the screen before it was answered — connecting would
// become impossible altogether.
//
// The error is injected through channel opening: it is the only seam
// through which the test reaches run. The origin of the error does not
// matter here — what is checked is how run reacts to it.
func TestRunDoesNotReportFailureWhenTheCoreIsAwaitingADecision(t *testing.T) {
	host := newFakeHost()
	channels := &fakeChannels{err: proxy.ErrPeerNotTrusted}
	m := NewManager(host, channels)

	if _, rpcErr := m.onConnect(connectRequest(t, validParams())); rpcErr != nil {
		t.Fatalf("onConnect: %v", rpcErr)
	}
	waitDone(t, m)

	for _, c := range host.callsTo("session.updateState") {
		p, ok := c.params.(updateStateParams)
		if ok && p.State == "error" {
			t.Fatalf("сессия объявлена ошибочной поверх заданного вопроса: %q", p.Error)
		}
	}
}

// But any other failure must reach the user just as before: a silent
// refusal would leave the tab in connecting forever.
func TestRunStillReportsOrdinaryFailures(t *testing.T) {
	host := newFakeHost()
	m := NewManager(host, &fakeChannels{err: errors.New("канал не открылся")})

	if _, rpcErr := m.onConnect(connectRequest(t, validParams())); rpcErr != nil {
		t.Fatalf("onConnect: %v", rpcErr)
	}
	waitDone(t, m)

	if got := host.lastState(t); got.State != "error" {
		t.Fatalf("состояние %q, ожидалось error", got.State)
	}
}
