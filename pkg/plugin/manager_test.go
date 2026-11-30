package plugin

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
)

type testPlugin struct {
	id       string
	log      *[]string
	startErr error
	env      Environment
}

func (p *testPlugin) ID() string { return p.id }
func (p *testPlugin) Init(_ context.Context, e Environment) error {
	p.env = e
	*p.log = append(*p.log, "init "+p.id)
	return nil
}
func (p *testPlugin) Start(context.Context) error {
	*p.log = append(*p.log, "start "+p.id)
	return p.startErr
}
func (p *testPlugin) Stop() error { *p.log = append(*p.log, "stop "+p.id); return nil }

func TestStartRollbackAndOrder(t *testing.T) {
	var got []string
	m := NewManager(hal.NewMockStationHAL("", "", ""), capability.Device{}, nil, nil)
	defer m.Close()
	_ = m.Register(&testPlugin{id: "a", log: &got})
	_ = m.Register(&testPlugin{id: "b", log: &got, startErr: errors.New("boom")})
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	want := []string{"init a", "init b", "start a", "start b", "stop b", "stop a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if m.List()[0].Active {
		t.Fatal("plugin remained active")
	}
}

func TestStopOrderAndLifecycle(t *testing.T) {
	var got []string
	m := NewManager(hal.NewMockStationHAL("", "", ""), capability.Device{}, nil, nil)
	defer m.Close()
	_ = m.Register(&testPlugin{id: "a", log: &got})
	_ = m.Register(&testPlugin{id: "b", log: &got})
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	want := []string{"init a", "init b", "start a", "start b", "stop b", "stop a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestRegisterValidation(t *testing.T) {
	m := NewManager(nil, capability.Device{}, nil, nil)
	defer m.Close()
	if err := m.Register(nil); err == nil {
		t.Fatal("nil plugin rejected")
	}
	if err := m.Register(&testPlugin{id: "", log: &[]string{}}); err == nil {
		t.Fatal("empty id rejected")
	}
	p := &testPlugin{id: "dup", log: &[]string{}}
	if err := m.Register(p); err != nil {
		t.Fatal(err)
	}
	if err := m.Register(p); err == nil {
		t.Fatal("duplicate rejected")
	}
}

func TestEnvironmentAndBus(t *testing.T) {
	m := NewManager(hal.NewMockStationHAL("", "", ""), capability.Device{}, nil, nil)
	defer m.Close()
	p := &testPlugin{id: "p", log: &[]string{}}
	_ = m.Register(p)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Emit lands on the bus with the plugin as source.
	sub, err := m.Bus().Subscribe(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	p.env.EmitEvent("custom.thing", 42)
	select {
	case ev := <-sub.Events:
		if ev.Type != "custom.thing" || ev.Source != "p" || ev.Data != 42 {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout")
	}

	// SubscribeEvents receives bus events.
	got := make(chan string, 4)
	unsub := p.env.SubscribeEvents(func(t string, _ any) { got <- t })
	m.Bus().Publish(events.Event{Type: "app.started"})
	select {
	case typ := <-got:
		if typ != "app.started" {
			t.Fatalf("unexpected type %q", typ)
		}
	case <-time.After(time.Second):
		t.Fatal("handler timeout")
	}
	unsub()
	unsub()
	m.Bus().Publish(events.Event{Type: "app.stopped"})
	select {
	case typ := <-got:
		t.Fatalf("unexpected event after unsubscribe: %q", typ)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestInitFailureResetsPhase(t *testing.T) {
	var log []string
	m := NewManager(hal.NewMockStationHAL("", "", ""), capability.Device{}, nil, nil)
	defer m.Close()
	boom := &failingInitPlugin{id: "bad", log: &log}
	_ = m.Register(boom)
	if err := m.Init(context.Background()); err == nil {
		t.Fatal("expected init error")
	}
	// After a failed init the manager is back in the registered phase.
	if err := m.Register(&testPlugin{id: "x", log: &log}); err != nil {
		t.Fatalf("register after failed init: %v", err)
	}
}

type failingInitPlugin struct {
	id  string
	log *[]string
}

func (p *failingInitPlugin) ID() string { return p.id }
func (p *failingInitPlugin) Init(_ context.Context, _ Environment) error {
	return errors.New("no hardware")
}
func (p *failingInitPlugin) Start(context.Context) error { return nil }
func (p *failingInitPlugin) Stop() error                 { return nil }

func TestPluginManagerCleansUpSubscriptionsOnStop(t *testing.T) {
	m := NewManager(hal.NewMockStationHAL("", "", ""), capability.Device{}, nil, nil)
	defer m.Close()
	var log []string
	p := &testPlugin{id: "p1", log: &log}
	_ = m.Register(p)
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	received := make(chan string, 10)
	p.env.SubscribeEvents(func(typ string, _ any) {
		received <- typ
	})

	m.Bus().Publish(events.Event{Type: "test.active"})
	select {
	case typ := <-received:
		if typ != "test.active" {
			t.Fatalf("unexpected type: %s", typ)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for event")
	}

	// Stop manager -> plugin subscriptions should be cleaned up automatically.
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}

	m.Bus().Publish(events.Event{Type: "test.after_stop"})
	select {
	case typ := <-received:
		t.Fatalf("unexpected event delivered after plugin Stop: %s", typ)
	case <-time.After(100 * time.Millisecond):
		// Success: no event received after stop.
	}
}
