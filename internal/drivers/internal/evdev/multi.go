package evdev

import (
	"context"
	"sync"

	"github.com/OpenYAS/yass/pkg/hal"
)

// MultiInput fans one or more evdev Listeners into a single hal.InputController
// stream and tracks the current microphone mute state.
type MultiInput struct {
	events    chan hal.InputEvent
	listeners []*Listener

	mu               sync.RWMutex
	muted            bool
	known            bool
	supportedButtons []string
	closeOnce        sync.Once
}

// NewMultiInput creates a MultiInput with an event channel buffered by buf.
func NewMultiInput(buf int) *MultiInput {
	if buf <= 0 {
		buf = 16
	}
	return &MultiInput{events: make(chan hal.InputEvent, buf)}
}

// Channel returns the writable event channel passed to evdev.New.
func (m *MultiInput) Channel() chan<- hal.InputEvent { return m.events }

// Add registers non-nil evdev listeners managed by Start and Stop.
func (m *MultiInput) Add(listeners ...*Listener) {
	for _, l := range listeners {
		if l != nil {
			m.listeners = append(m.listeners, l)
		}
	}
}

// SetMuted updates the confirmed microphone mute state.
func (m *MultiInput) SetMuted(muted bool) {
	m.SetMuteState(muted, true)
}

// SetMuteState updates the microphone mute state and whether it has been
// verified from hardware (known=false means unreadable or uninitialized).
func (m *MultiInput) SetMuteState(muted, known bool) {
	m.mu.Lock()
	m.muted = muted
	m.known = known
	m.mu.Unlock()
}

// Start launches all registered listeners.
func (m *MultiInput) Start(ctx context.Context) {
	for _, l := range m.listeners {
		l.Start(ctx)
	}
}

// Stop stops all listeners and closes the public Events channel once.
func (m *MultiInput) Stop() {
	for _, l := range m.listeners {
		l.Stop()
	}
	m.closeOnce.Do(func() { close(m.events) })
}

func (m *MultiInput) Events() <-chan hal.InputEvent { return m.events }

func (m *MultiInput) IsMicMuted() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.muted
}

// MicMuteState reports the hardware mic mute state and whether it has been
// confirmed from hardware (known=false if device open or ioctl probe failed).
func (m *MultiInput) MicMuteState() (muted bool, known bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.muted, m.known
}

// SetSupportedButtons records the verified logical button names exposed by the
// underlying driver profile.
func (m *MultiInput) SetSupportedButtons(buttons ...string) {
	m.mu.Lock()
	m.supportedButtons = append([]string(nil), buttons...)
	m.mu.Unlock()
}

// InputState reports hardware mute status and supported input metadata.
func (m *MultiInput) InputState() hal.InputState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var btns []string
	if len(m.supportedButtons) > 0 {
		btns = append([]string(nil), m.supportedButtons...)
	}
	return hal.InputState{
		MicMuted:           m.muted,
		MicMuteKnown:       m.known,
		ButtonsAvailable:   len(btns) > 0 || len(m.listeners) > 0,
		MicSwitchAvailable: m.known,
		SupportedButtons:   btns,
	}
}

// Count returns the number of registered evdev listeners.
func (m *MultiInput) Count() int { return len(m.listeners) }
