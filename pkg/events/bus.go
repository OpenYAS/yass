// Package events provides an in-process publish/subscribe bus used to
// distribute lifecycle and hardware events to plugins and IPC clients.
package events

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Event types emitted by the runtime and plugins.
const (
	TypeButton        = "input.button"   // data: hal.InputEvent
	TypeAppStarted    = "app.started"    // data: app name
	TypeAppStopped    = "app.stopped"    // data: app name
	TypeAppCrashed    = "app.crashed"    // data: app name
	TypePluginStarted = "plugin.started" // data: plugin id
	TypePluginStopped = "plugin.stopped" // data: plugin id
	TypePluginFailed  = "plugin.failed"  // data: plugin id
	TypeCustom        = "plugin.event"   // data: plugin-defined
)

// Event is one message on the bus. Data is producer-defined; for events
// crossing the IPC boundary it must be JSON-marshalable.
type Event struct {
	Type   string    `json:"type"`
	Source string    `json:"source"`
	Data   any       `json:"data,omitempty"`
	Time   time.Time `json:"time"`
}

// ErrOverflow is reported to a subscriber that could not keep up: the
// subscription is disconnected instead of blocking publishers.
var ErrOverflow = errors.New("event subscriber overflow: subscription disconnected")

// ErrClosed is reported when an operation is attempted on a closed bus.
var ErrClosed = errors.New("event bus is closed")

// Bus is a fan-out event bus. Publish never blocks: slow subscribers are
// disconnected with ErrOverflow. Bus is safe for concurrent use.
type Bus struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	closed bool
	subs   map[*Subscription]struct{}
}

// Subscription is one subscriber's view of the bus.
type Subscription struct {
	Events <-chan Event
	events chan Event
	bus    *Bus
	cancel context.CancelFunc
	err    error // protected by bus.mu
}

// NewBus creates a bus that stops distributing when ctx is done.
func NewBus(ctx context.Context) *Bus {
	ctx, cancel := context.WithCancel(ctx)
	b := &Bus{ctx: ctx, cancel: cancel, done: make(chan struct{}), subs: make(map[*Subscription]struct{})}
	go func() {
		defer close(b.done)
		<-ctx.Done()
		b.mu.Lock()
		b.closed = true
		for sub := range b.subs {
			err := ctx.Err()
			if err == nil {
				err = ErrClosed
			}
			b.removeLocked(sub, err)
		}
		b.mu.Unlock()
	}()
	return b
}

// Subscribe registers a subscriber with a buffer of size buf (minimum 1).
// The subscription ends when its context is done, Close is called, the
// subscriber overflows, or the bus is closed.
func (b *Bus) Subscribe(ctx context.Context, buf int) (*Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if buf < 1 {
		buf = 1
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, ErrClosed
	}
	if err := b.ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	ch := make(chan Event, buf)
	sub := &Subscription{Events: ch, events: ch, bus: b, cancel: cancel}
	b.subs[sub] = struct{}{}
	go func() {
		var closeErr error
		select {
		case <-ctx.Done():
			closeErr = ctx.Err()
		case <-b.done:
			closeErr = b.ctx.Err()
			if closeErr == nil {
				closeErr = ErrClosed
			}
		}
		b.mu.Lock()
		b.removeLocked(sub, closeErr)
		b.mu.Unlock()
	}()
	return sub, nil
}

// Publish sends ev to every active subscriber. It never blocks; a
// subscriber whose buffer is full is disconnected with ErrOverflow.
func (b *Bus) Publish(ev Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	for sub := range b.subs {
		select {
		case sub.events <- ev:
		default:
			b.removeLocked(sub, ErrOverflow)
		}
	}
}

func (b *Bus) removeLocked(sub *Subscription, err error) {
	if _, ok := b.subs[sub]; !ok {
		return
	}
	delete(b.subs, sub)
	if sub.err == nil {
		sub.err = err
	}
	close(sub.events)
	sub.cancel()
}

// Close unsubscribes the subscription. Close is idempotent.
func (s *Subscription) Close() {
	s.bus.mu.Lock()
	s.bus.removeLocked(s, context.Canceled)
	s.bus.mu.Unlock()
}

// Err returns the reason the subscription ended, or nil while active.
func (s *Subscription) Err() error {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	return s.err
}

// Close stops the bus. Close is idempotent.
func (b *Bus) Close() error {
	b.cancel()
	<-b.done
	return nil
}
