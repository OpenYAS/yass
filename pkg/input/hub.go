// Package input provides fan-out for hardware input events: a hub that
// takes exclusive ownership of the raw event stream and distributes it to
// independent subscribers.
package input

import (
	"context"
	"errors"
	"sync"

	"github.com/OpenYAS/yass/pkg/hal"
)

// ErrOverflow is delivered to a subscriber that could not keep up: the
// subscription is disconnected instead of blocking hardware input or
// silently dropping selected events.
var ErrOverflow = errors.New("input subscriber overflow: subscription disconnected")

// Source is the raw input stream; hal.InputController satisfies it.
type Source interface {
	Events() <-chan hal.InputEvent
	IsMicMuted() bool
}

// Hub is the sole reader of a device's raw input. All local controls and
// telemetry must subscribe to the same Hub, never to the raw source as
// well. Slow subscribers are disconnected with ErrOverflow, not allowed
// to block hardware controls or cause silent, selective event loss.
type Hub struct {
	source Source
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
	closed bool
	subs   map[*Subscription]struct{}
}

// Subscription is one subscriber's view of the hub.
type Subscription struct {
	Events <-chan hal.InputEvent
	events chan hal.InputEvent
	hub    *Hub
	cancel context.CancelFunc
	err    error // protected by hub.mu
}

// NewHub starts distributing events from source until ctx is done.
func NewHub(ctx context.Context, source Source) *Hub {
	ctx, cancel := context.WithCancel(ctx)
	h := &Hub{source: source, ctx: ctx, cancel: cancel, done: make(chan struct{}), subs: make(map[*Subscription]struct{})}
	go h.run()
	return h
}

func (h *Hub) run() {
	defer close(h.done)
	defer func() {
		h.mu.Lock()
		h.closed = true
		for sub := range h.subs {
			err := h.ctx.Err()
			if err == nil {
				err = hal.ErrUnavailable
			}
			h.removeLocked(sub, err)
		}
		h.mu.Unlock()
	}()
	if h.source == nil {
		return
	}
	source := h.source.Events()
	for {
		select {
		case <-h.ctx.Done():
			return
		case ev, ok := <-source:
			if !ok {
				return
			}
			h.mu.Lock()
			for sub := range h.subs {
				select {
				case sub.events <- ev:
				default:
					h.removeLocked(sub, ErrOverflow)
				}
			}
			h.mu.Unlock()
		}
	}
}

func (h *Hub) removeLocked(sub *Subscription, err error) {
	if _, ok := h.subs[sub]; !ok {
		return
	}
	delete(h.subs, sub)
	if sub.err == nil {
		sub.err = err
	}
	close(sub.events)
	sub.cancel()
}

// Subscribe registers a new subscriber. The returned Subscription carries
// a buffered channel; Close stops it.
func (h *Hub) Subscribe(ctx context.Context) (*Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.source == nil || h.ctx.Err() != nil {
		return nil, hal.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	ch := make(chan hal.InputEvent, 64)
	sub := &Subscription{Events: ch, events: ch, hub: h, cancel: cancel}
	h.subs[sub] = struct{}{}
	go func() {
		var closeErr error
		select {
		case <-ctx.Done():
			closeErr = ctx.Err()
		case <-h.done:
			closeErr = h.ctx.Err()
			if closeErr == nil {
				closeErr = hal.ErrUnavailable
			}
		}
		h.mu.Lock()
		h.removeLocked(sub, closeErr)
		h.mu.Unlock()
	}()
	return sub, nil
}

// Close unsubscribes the subscription. Close is idempotent.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	s.hub.removeLocked(s, context.Canceled)
	s.hub.mu.Unlock()
}

// Err returns the reason the subscription ended, or nil while active.
func (s *Subscription) Err() error {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.err
}

// Close stops the hub and all subscriptions. Close is idempotent.
func (h *Hub) Close() error {
	h.cancel()
	<-h.done
	return nil
}

// IsMicMuted delegates to the underlying source.
func (h *Hub) IsMicMuted() bool {
	return h.source != nil && h.source.IsMicMuted()
}

// MicMuteState reports the hardware mic mute state and whether it has been
// verified from the underlying source. If the source does not implement
// hal.MicMuteStateController, known is false (never fabricated).
func (h *Hub) MicMuteState() (muted bool, known bool) {
	if h.source == nil {
		return false, false
	}
	if ms, ok := h.source.(hal.MicMuteStateController); ok {
		return ms.MicMuteState()
	}
	return h.source.IsMicMuted(), false
}
