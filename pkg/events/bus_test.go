package events

import (
	"context"
	"testing"
	"time"
)

func TestBus_PublishSubscribe(t *testing.T) {
	b := NewBus(context.Background())
	defer b.Close()

	sub, err := b.Subscribe(context.Background(), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	b.Publish(Event{Type: TypeButton, Source: "test", Data: "x"})

	select {
	case ev, ok := <-sub.Events:
		if !ok || ev.Type != TypeButton || ev.Source != "test" {
			t.Fatalf("unexpected event %+v ok=%v", ev, ok)
		}
		if ev.Time.IsZero() {
			t.Fatal("Publish must stamp time")
		}
	case <-time.After(time.Second):
		t.Fatal("timeout")
	}
}

func TestBus_MultipleSubscribers(t *testing.T) {
	b := NewBus(context.Background())
	defer b.Close()

	s1, _ := b.Subscribe(context.Background(), 4)
	defer s1.Close()
	s2, _ := b.Subscribe(context.Background(), 4)
	defer s2.Close()

	b.Publish(Event{Type: TypeAppStarted})
	for i, s := range []*Subscription{s1, s2} {
		select {
		case <-s.Events:
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d timeout", i)
		}
	}
}

func TestBus_SlowSubscriberDisconnected(t *testing.T) {
	b := NewBus(context.Background())
	defer b.Close()

	slow, _ := b.Subscribe(context.Background(), 2)
	fast, _ := b.Subscribe(context.Background(), 32)
	defer fast.Close()

	for i := 0; i < 10; i++ {
		b.Publish(Event{Type: TypeButton})
	}

	// slow channel must close after overflow
	for range slow.Events {
	}
	if slow.Err() != ErrOverflow {
		t.Fatalf("expected ErrOverflow, got %v", slow.Err())
	}

	// fast subscriber must have received all events
	for i := 0; i < 10; i++ {
		select {
		case <-fast.Events:
		case <-time.After(time.Second):
			t.Fatalf("fast subscriber lost event %d", i)
		}
	}
}

func TestBus_SubscribeAfterClose(t *testing.T) {
	b := NewBus(context.Background())
	_ = b.Close()
	if _, err := b.Subscribe(context.Background(), 1); err != ErrClosed {
		t.Fatalf("expected ErrClosed, got %v", err)
	}
	// Publish after close must not panic.
	b.Publish(Event{Type: "x"})
}

func TestBus_CloseEndsSubscriptions(t *testing.T) {
	b := NewBus(context.Background())
	sub, err := b.Subscribe(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	_ = b.Close()
	for range sub.Events {
	}
	if sub.Err() == nil {
		t.Fatal("expected subscription error after bus close")
	}
}

func TestBus_ContextEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	b := NewBus(ctx)
	sub, err := b.Subscribe(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-b.done:
	case <-time.After(time.Second):
		t.Fatal("bus did not stop on context end")
	}
	for range sub.Events {
	}
	if sub.Err() == nil {
		t.Fatal("expected subscription error")
	}
}

func BenchmarkBus_PublishNoSubs(b *testing.B) {
	bus := NewBus(context.Background())
	defer bus.Close()
	ev := Event{Type: TypeButton, Source: "bench"}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		bus.Publish(ev)
	}
}

func BenchmarkBus_PublishWithSubscribers(b *testing.B) {
	bus := NewBus(context.Background())
	defer bus.Close()
	sub, _ := bus.Subscribe(context.Background(), 1024)
	defer sub.Close()
	go func() {
		for range sub.Events {
		}
	}()
	ev := Event{Type: TypeButton, Source: "bench"}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		bus.Publish(ev)
	}
}

func BenchmarkBus_SubscribeUnsubscribe(b *testing.B) {
	bus := NewBus(context.Background())
	defer bus.Close()
	ctx := context.Background()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sub, _ := bus.Subscribe(ctx, 16)
		sub.Close()
	}
}
