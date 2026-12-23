package transport_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"xqs-plugin-rdp/internal/transport"
)

func TestSendWindowSpendsInitialCredit(t *testing.T) {
	w := transport.NewSendWindow(4)
	for i := 0; i < 4; i++ {
		if err := w.Acquire(context.Background()); err != nil {
			t.Fatalf("Acquire #%d: %v", i, err)
		}
	}
	if got := w.Available(); got != 0 {
		t.Fatalf("Available = %d, ожидался 0", got)
	}
}

// Sending beyond granted credit kills the process on the core's side, so at
// zero the sender MUST wait, not slip through.
func TestSendWindowBlocksAtZeroAndWakesOnGrant(t *testing.T) {
	w := transport.NewSendWindow(1)
	if err := w.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	acquired := make(chan error, 1)
	go func() { acquired <- w.Acquire(context.Background()) }()

	select {
	case err := <-acquired:
		t.Fatalf("Acquire на нулевом кредите не заблокировался: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	w.Grant(2)
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("Acquire после пополнения: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Acquire не проснулся после пополнения")
	}
	if got := w.Available(); got != 1 {
		t.Fatalf("Available = %d, ожидался 1 (выдали 2, потратили 1)", got)
	}
}

// Context cancellation must wake the waiter: otherwise closing a session hangs
// on a sender waiting for credit that nobody will grant anymore.
func TestSendWindowRespectsContextCancellation(t *testing.T) {
	w := transport.NewSendWindow(0)
	ctx, cancel := context.WithCancel(context.Background())

	acquired := make(chan error, 1)
	go func() { acquired <- w.Acquire(ctx) }()
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-acquired:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, ожидался context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Acquire не проснулся на отмене контекста")
	}
}

func TestSendWindowCloseWakesWaiters(t *testing.T) {
	w := transport.NewSendWindow(0)
	acquired := make(chan error, 1)
	go func() { acquired <- w.Acquire(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	w.Close()

	select {
	case err := <-acquired:
		if !errors.Is(err, transport.ErrClosed) {
			t.Fatalf("err = %v, ожидалась ErrClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Acquire не проснулся на закрытии окна")
	}
	if err := w.Acquire(context.Background()); !errors.Is(err, transport.ErrClosed) {
		t.Fatalf("Acquire на закрытом окне: %v", err)
	}
}

func TestSendWindowIsSafeUnderConcurrency(t *testing.T) {
	const grants = 200
	w := transport.NewSendWindow(0)

	var wg sync.WaitGroup
	wg.Add(grants)
	for i := 0; i < grants; i++ {
		go func() {
			defer wg.Done()
			if err := w.Acquire(context.Background()); err != nil {
				t.Errorf("Acquire: %v", err)
			}
		}()
	}
	for i := 0; i < grants; i++ {
		w.Grant(1)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("не все отправители получили кредит")
	}
	if got := w.Available(); got != 0 {
		t.Fatalf("Available = %d, ожидался 0", got)
	}
}

// The inbound half. More interesting than the outbound one: holding grants
// back is our only lever of pressure on the source.
func TestRecvWindowGrantsAsDataIsConsumed(t *testing.T) {
	var granted []int
	r := transport.NewRecvWindow(8, func(n int) { granted = append(granted, n) })

	// Until something is consumed, no grants go out.
	if len(granted) != 0 {
		t.Fatalf("гранты выданы до потребления: %v", granted)
	}
	for i := 0; i < 8; i++ {
		r.Consumed(1)
	}
	total := 0
	for _, n := range granted {
		total += n
	}
	if total != 8 {
		t.Fatalf("выдано %d кредитов, потреблено 8", total)
	}
}

// The key property for the window coupling: while grants are held they do NOT
// reach the host, and the source stops. This is how tcp-relay is regulated by
// the state of embed-stream.
func TestRecvWindowHoldSuppressesGrantsAndReleaseFlushesThem(t *testing.T) {
	var granted []int
	r := transport.NewRecvWindow(8, func(n int) { granted = append(granted, n) })

	r.Hold()
	for i := 0; i < 5; i++ {
		r.Consumed(1)
	}
	if len(granted) != 0 {
		t.Fatalf("во время удержания выданы гранты: %v", granted)
	}

	r.Release()
	total := 0
	for _, n := range granted {
		total += n
	}
	if total != 5 {
		t.Fatalf("после освобождения выдано %d, ожидалось 5", total)
	}
}

// Holding is idempotent and nested: the coupling may hold the window from
// several places, and one release must not drop all of the pressure.
func TestRecvWindowHoldIsNested(t *testing.T) {
	var granted []int
	r := transport.NewRecvWindow(8, func(n int) { granted = append(granted, n) })

	r.Hold()
	r.Hold()
	r.Consumed(3)
	r.Release()
	if len(granted) != 0 {
		t.Fatalf("одно освобождение из двух отпустило давление: %v", granted)
	}
	r.Release()
	if len(granted) == 0 {
		t.Fatal("после парного освобождения гранты не выданы")
	}
}

// A superfluous release is a caller defect, and it must not turn into "the
// hold went negative", after which the window would never hold again.
func TestRecvWindowExtraReleaseDoesNotUnderflow(t *testing.T) {
	var granted []int
	r := transport.NewRecvWindow(8, func(n int) { granted = append(granted, n) })

	r.Release()
	r.Release()
	r.Hold()
	r.Consumed(2)
	if len(granted) != 0 {
		t.Fatalf("удержание не сработало после лишних освобождений: %v", granted)
	}
}

// Held is what the coupling decides on, and Capacity is what it compares the
// remainder against. Both must tell the truth, or pressure gets applied at the
// wrong time.
func TestRecvWindowReportsHoldStateAndCapacity(t *testing.T) {
	r := transport.NewRecvWindow(8, func(int) {})
	if r.Capacity() != 8 {
		t.Fatalf("Capacity = %d, ожидалось 8", r.Capacity())
	}
	if r.Held() {
		t.Fatal("новое окно не должно быть удержано")
	}
	r.Hold()
	if !r.Held() {
		t.Fatal("Held не отражает удержание")
	}
	r.Release()
	if r.Held() {
		t.Fatal("Held не сбросился после освобождения")
	}
}

// A window with no grant recipient must not crash: that makes it convenient in
// tests and on paths where there is nobody to acknowledge to.
func TestRecvWindowToleratesNilGrantFunc(t *testing.T) {
	r := transport.NewRecvWindow(4, nil)
	r.Consumed(2)
	r.Hold()
	r.Consumed(1)
	r.Release()
}
