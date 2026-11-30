package plugin

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
)

// Manager runs trusted Go plugins deterministically and rolls back failed
// starts. All events flow through one bus; the manager creates and owns
// a private bus when none is supplied.
type Manager struct {
	mu      sync.RWMutex
	hal     hal.StationHAL
	caps    capability.Device
	logger  *log.Logger
	bus     *events.Bus
	ownsBus bool
	plugins map[string]Plugin
	order   []string
	running []string
	phase   string

	subsMu sync.Mutex
	subs   map[string][]func()
}

// NewManager creates a manager. caps may be zero; bus may be nil, in
// which case a private bus is created and closed by Close.
func NewManager(h hal.StationHAL, caps capability.Device, bus *events.Bus, logger *log.Logger) *Manager {
	if logger == nil {
		logger = log.Default()
	}
	ownsBus := bus == nil
	if ownsBus {
		bus = events.NewBus(context.Background())
	}
	return &Manager{
		hal:     h,
		caps:    caps.Normalize(),
		logger:  logger,
		bus:     bus,
		ownsBus: ownsBus,
		plugins: make(map[string]Plugin),
		phase:   "registered",
		subs:    make(map[string][]func()),
	}
}

// Bus returns the event bus shared by the host and all plugins.
func (m *Manager) Bus() *events.Bus { return m.bus }

// Close releases the private bus, if one was created.
func (m *Manager) Close() {
	m.cleanAllSubs()
	if m.ownsBus {
		_ = m.bus.Close()
	}
}

func (m *Manager) registerSub(owner string, unsub func()) {
	m.subsMu.Lock()
	defer m.subsMu.Unlock()
	m.subs[owner] = append(m.subs[owner], unsub)
}

func (m *Manager) cleanSubs(owner string) {
	m.subsMu.Lock()
	unsubs := m.subs[owner]
	delete(m.subs, owner)
	m.subsMu.Unlock()
	for _, fn := range unsubs {
		fn()
	}
}

func (m *Manager) cleanAllSubs() {
	m.subsMu.Lock()
	all := m.subs
	m.subs = make(map[string][]func())
	m.subsMu.Unlock()
	for _, unsubs := range all {
		for _, fn := range unsubs {
			fn()
		}
	}
}

// Register adds a plugin before initialization. Registration order is the
// init/start order.
func (m *Manager) Register(p Plugin) error {
	if p == nil || p.ID() == "" {
		return errors.New("plugin ID required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.phase != "registered" {
		return errors.New("cannot register after initialization")
	}
	if _, exists := m.plugins[p.ID()]; exists {
		return fmt.Errorf("duplicate plugin %q", p.ID())
	}
	m.plugins[p.ID()] = p
	m.order = append(m.order, p.ID())
	return nil
}

// Init initializes every registered plugin in order. On failure the
// manager returns to "registered" and may be re-initialized.
func (m *Manager) Init(ctx context.Context) error {
	m.mu.Lock()
	if m.phase != "registered" {
		m.mu.Unlock()
		return errors.New("invalid init phase")
	}
	m.phase = "initializing"
	order := append([]string(nil), m.order...)
	m.mu.Unlock()
	for _, id := range order {
		if err := ctx.Err(); err != nil {
			m.reset()
			return err
		}
		if err := m.plugins[id].Init(ctx, &environment{manager: m, owner: id}); err != nil {
			m.reset()
			return fmt.Errorf("init %s: %w", id, err)
		}
	}
	m.mu.Lock()
	m.phase = "ready"
	m.mu.Unlock()
	return nil
}

// Start starts every plugin in order. If one fails, the partially started
// set is stopped in reverse order and the manager returns to "ready".
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.phase != "ready" {
		m.mu.Unlock()
		return errors.New("manager not ready")
	}
	m.phase = "starting"
	order := append([]string(nil), m.order...)
	m.mu.Unlock()
	started := make([]string, 0, len(order))
	for _, id := range order {
		var err error
		if err = ctx.Err(); err == nil {
			err = m.plugins[id].Start(ctx)
		}
		if err != nil {
			var stops []error
			// Start may have acquired resources before returning an error.
			m.cleanSubs(id)
			if e := m.plugins[id].Stop(); e != nil {
				stops = append(stops, fmt.Errorf("stop partially started %s: %w", id, e))
			}
			for i := len(started) - 1; i >= 0; i-- {
				m.cleanSubs(started[i])
				if e := m.plugins[started[i]].Stop(); e != nil {
					stops = append(stops, fmt.Errorf("stop %s: %w", started[i], e))
				}
			}
			m.mu.Lock()
			m.phase = "ready"
			m.running = nil
			m.mu.Unlock()
			m.publish(events.Event{Type: events.TypePluginFailed, Source: id, Data: err.Error()})
			return errors.Join(append([]error{fmt.Errorf("start %s: %w", id, err)}, stops...)...)
		}
		started = append(started, id)
		m.publish(events.Event{Type: events.TypePluginStarted, Source: id})
	}
	m.mu.Lock()
	m.running = started
	m.phase = "running"
	m.mu.Unlock()
	return nil
}

// Stop stops all running plugins in reverse order.
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.phase != "running" {
		m.mu.Unlock()
		return errors.New("manager is not running")
	}
	m.phase = "stopping"
	running := append([]string(nil), m.running...)
	m.mu.Unlock()
	var errs []error
	for i := len(running) - 1; i >= 0; i-- {
		m.cleanSubs(running[i])
		if err := m.plugins[running[i]].Stop(); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", running[i], err))
		}
		m.publish(events.Event{Type: events.TypePluginStopped, Source: running[i]})
	}
	m.mu.Lock()
	m.running = nil
	m.phase = "ready"
	m.mu.Unlock()
	return errors.Join(errs...)
}

// List returns registered plugins with their running state.
func (m *Manager) List() []Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	active := make(map[string]bool, len(m.running))
	for _, id := range m.running {
		active[id] = true
	}
	out := make([]Info, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, Info{ID: id, Active: active[id]})
	}
	return out
}

func (m *Manager) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.running = nil
	m.phase = "registered"
}

func (m *Manager) publish(ev events.Event) {
	m.bus.Publish(ev)
}

type environment struct {
	manager *Manager
	owner   string
}

func (e *environment) HAL() hal.StationHAL             { return e.manager.hal }
func (e *environment) Capabilities() capability.Device { return e.manager.caps }
func (e *environment) Logger() *log.Logger             { return e.manager.logger }

// Events returns the host event bus. Subscriptions use overflow
// disconnect semantics: a plugin that cannot keep up is unsubscribed
// rather than allowed to block event producers.
func (e *environment) Events() *events.Bus { return e.manager.bus }

// EmitEvent publishes an event with this plugin as the source. Delivery
// is asynchronous.
func (e *environment) EmitEvent(eventType string, data any) {
	t := eventType
	if t == "" {
		t = events.TypeCustom
	}
	e.manager.publish(events.Event{Type: t, Source: e.owner, Data: data})
}

// SubscribeEvents registers a handler for bus events. Delivery happens
// on a separate goroutine; the returned unsubscribe function is
// idempotent and stops the handler. All active handlers belonging to a
// plugin are stopped automatically when the plugin stops or rolls back.
func (e *environment) SubscribeEvents(cb EventHandler) (unsubscribe func()) {
	if cb == nil {
		cb = func(string, any) {}
	}
	sub, err := e.manager.bus.Subscribe(context.Background(), 32)
	if err != nil {
		return func() {}
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				e.manager.logger.Printf("[plugin] panic in event handler for %s: %v", e.owner, r)
			}
		}()
		for ev := range sub.Events {
			func() {
				defer func() {
					if r := recover(); r != nil {
						e.manager.logger.Printf("[plugin] panic in event handler for %s: %v", e.owner, r)
					}
				}()
				cb(ev.Type, ev.Data)
			}()
		}
	}()
	var once sync.Once
	unsub := func() { once.Do(sub.Close) }
	e.manager.registerSub(e.owner, unsub)
	return unsub
}
