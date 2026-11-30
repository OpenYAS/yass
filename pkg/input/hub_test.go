package input

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

// fakeSource is a controllable hal.InputController.
type fakeSource struct {
	mu     sync.Mutex
	events chan hal.InputEvent
	muted  bool
}

func newFakeSource() *fakeSource {
	return newFakeSourceCap(16)
}

func newFakeSourceCap(cap int) *fakeSource {
	return &fakeSource{events: make(chan hal.InputEvent, cap)}
}

func (f *fakeSource) Events() <-chan hal.InputEvent { return f.events }

func (f *fakeSource) IsMicMuted() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.muted
}

func (f *fakeSource) emit(ev hal.InputEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case f.events <- ev:
	default:
	}
}

func TestHub_FanOut(t *testing.T) {
	src := newFakeSource()
	h := NewHub(context.Background(), src)
	defer h.Close()

	s1, err := h.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s1.Close()
	s2, err := h.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	src.emit(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true})

	for i, s := range []*Subscription{s1, s2} {
		select {
		case ev, ok := <-s.Events:
			if !ok || ev.Button != hal.ButtonVolumeUp {
				t.Errorf("subscriber %d: unexpected event %+v ok=%v", i, ev, ok)
			}
		case <-time.After(time.Second):
			t.Errorf("subscriber %d: timeout", i)
		}
	}
}

func TestHub_SlowSubscriberDisconnected(t *testing.T) {
	// A source channel large enough to hold every emitted event, so the
	// test is not affected by emit drops while the hub goroutine spins up.
	src := newFakeSourceCap(256)
	h := NewHub(context.Background(), src)
	defer h.Close()

	slow, err := h.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fast, err := h.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer fast.Close()

	// Drain the fast subscriber in background so it never overflows.
	var fastReceived sync.Once
	fastGotEvent := make(chan struct{})
	go func() {
		for range fast.Events {
			fastReceived.Do(func() { close(fastGotEvent) })
		}
	}()

	// Do not drain slow.Events yet so its buffer (64) fills up and overflows.
	deadline := time.After(3 * time.Second)
	for slow.Err() == nil {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for slow subscriber to overflow")
		default:
			src.emit(hal.InputEvent{Button: hal.ButtonAction})
			time.Sleep(200 * time.Microsecond)
		}
	}

	// Once overflowed, the channel is closed. Drain the remaining buffered events.
	for range slow.Events {
	}
	if slow.Err() != ErrOverflow {
		t.Fatalf("expected ErrOverflow, got %v", slow.Err())
	}

	// Ensure fast subscriber was receiving and is still alive.
	select {
	case <-fastGotEvent:
	case <-time.After(time.Second):
		t.Fatal("fast subscriber received no events")
	}
	if fast.Err() != nil {
		t.Fatalf("fast subscription should still be alive, got: %v", fast.Err())
	}
}

func TestHub_Unsubscribe(t *testing.T) {
	src := newFakeSource()
	h := NewHub(context.Background(), src)
	defer h.Close()

	s, err := h.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s.Close() // idempotent

	src.emit(hal.InputEvent{Button: hal.ButtonAction})
	select {
	case _, ok := <-s.Events:
		if ok {
			t.Fatal("unexpected event after unsubscribe")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("channel not closed after unsubscribe")
	}
}

func TestHub_CloseClosesAll(t *testing.T) {
	src := newFakeSource()
	h := NewHub(context.Background(), src)

	s, err := h.Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	for range s.Events {
	}
	if s.Err() == nil {
		t.Fatal("expected subscription error after hub close")
	}

	// Subscribing after close fails.
	if _, err := h.Subscribe(context.Background()); err == nil {
		t.Fatal("expected error after close")
	}
}

func TestHub_MicMutedDelegation(t *testing.T) {
	src := newFakeSource()
	h := NewHub(context.Background(), src)
	defer h.Close()

	if h.IsMicMuted() {
		t.Fatal("expected not muted")
	}
	src.mu.Lock()
	src.muted = true
	src.mu.Unlock()
	if !h.IsMicMuted() {
		t.Fatal("expected muted")
	}

	nilHub := NewHub(context.Background(), nil)
	defer nilHub.Close()
	if muted, known := nilHub.MicMuteState(); muted || known {
		t.Fatalf("nil source MicMuteState = (%v, %v), want (false, false)", muted, known)
	}
}

func TestHub_NilSource(t *testing.T) {
	h := NewHub(context.Background(), nil)
	defer h.Close()
	if _, err := h.Subscribe(context.Background()); err == nil {
		t.Fatal("expected unavailable without source")
	}
}

func BenchmarkHub_FanOut(b *testing.B) {
	src := newFakeSourceCap(1024)
	h := NewHub(context.Background(), src)
	defer h.Close()

	sub, _ := h.Subscribe(context.Background())
	defer sub.Close()
	go func() {
		for range sub.Events {
		}
	}()

	ev := hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		src.emit(ev)
	}
}
