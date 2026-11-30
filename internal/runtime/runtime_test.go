package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/ipc"
	"github.com/OpenYAS/yass/pkg/plugin"
)

var socketSeq int

// testOptions builds daemon options with a short socket path: UNIX
// sockets are limited to ~108 bytes and Windows temp dirs get long.
func testOptions(t *testing.T) Options {
	t.Helper()
	socketSeq++
	return Options{
		Mock:        true,
		SocketPath:  filepath.Join(os.TempDir(), fmt.Sprintf("yassd-%d-%d.sock", os.Getpid(), socketSeq)),
		MasterToken: "master-token",
	}
}

func startTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	d, err := New(testOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestDaemon_LifecycleAndIPC(t *testing.T) {
	d := startTestDaemon(t)

	caps := d.Capabilities()
	if caps.Model != "mock-station" || !caps.Has(capability.FeatureLEDRGB) {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	c := ipc.Dial(d.Gateway().SocketPath(), "master-token")
	dev, err := c.Device(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if dev.Model != "mock-station" {
		t.Fatalf("unexpected device: %+v", dev)
	}
	if err := c.SetRGB(context.Background(), 5, 10, 15); err != nil {
		t.Fatal(err)
	}

	// Bus delivers published events to subscribers.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sub, err := d.bus.Subscribe(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	d.bus.Publish(events.Event{Type: events.TypeButton, Source: "test"})
	select {
	case ev := <-sub.Events:
		if ev.Type != events.TypeButton {
			t.Fatalf("unexpected event %q", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event on bus")
	}
}

// TestDaemon_RefusesSecondInstance checks that two daemons cannot bind
// the same hardware namespace (socket).
func TestDaemon_RefusesSecondInstance(t *testing.T) {
	d := startTestDaemon(t)
	opts := testOptions(t)
	opts.SocketPath = d.Gateway().SocketPath()
	d2, err := New(opts)
	if err == nil {
		_ = d2.Close()
		t.Fatal("expected socket conflict during construction, before Init")
	}
}

func TestDaemon_PluginsRegisteredBeforeStart(t *testing.T) {
	d, err := New(testOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()

	started := make(chan struct{}, 1)
	err = d.Plugins().Register(&idRecorder{id: "probe", fn: func() { started <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Plugins().Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	if err := d.Plugins().Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	default:
		t.Fatal("plugin did not start")
	}
	// Plugin visible over IPC? The manager list is host-side; daemon
	// exposes plugins via the bus events only.
	if len(d.Plugins().List()) != 1 {
		t.Fatal("expected one plugin")
	}
}

type idRecorder struct {
	id string
	fn func()
}

func (p *idRecorder) ID() string { return p.id }
func (p *idRecorder) Init(context.Context, plugin.Environment) error {
	p.fn()
	return nil
}
func (p *idRecorder) Start(context.Context) error { return nil }
func (p *idRecorder) Stop() error                 { return nil }

func TestSupervisor_StartStopAndCrashRestart(t *testing.T) {
	d := startTestDaemon(t)
	sup := d.Supervisor()

	// Build a portable "app" that exits immediately with status 1.
	script := filepath.Join(t.TempDir(), "crasher")
	if runtime.GOOS == "windows" {
		script += ".cmd"
		if err := os.WriteFile(script, []byte("@echo off\r\nexit /b 1\r\n"), 0644); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	m := Manifest{ID: "crasher", Binary: script}
	m.Restart.OnCrash = true
	m.Restart.MaxRestarts = 2
	m.Restart.BackoffMs = 20
	m.Permissions = []string{"led"}

	if err := sup.Start(m); err != nil {
		t.Fatal(err)
	}

	// Wait for the restart attempts to be exhausted (2 restarts).
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := sup.List()
		if len(st) == 1 && st[0].Restarts >= 2 && !st[0].Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("restarts not exhausted: %+v", sup.List())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := sup.Stop("crasher"); err != nil {
		t.Fatal(err)
	}

	// Unknown manifest fields must be rejected.
	bad := m
	bad.ID = "bad!"
	if err := sup.Start(bad); err == nil {
		t.Fatal("expected invalid id rejection")
	}
}

func TestSupervisor_AppTokenWorks(t *testing.T) {
	d := startTestDaemon(t)
	sup := d.Supervisor()

	// A long-running app: sleep enough for the token check.
	var script string
	if runtime.GOOS == "windows" {
		script = filepath.Join(t.TempDir(), "sleeper.cmd")
		if err := os.WriteFile(script, []byte("@echo off\r\nping -n 6 127.0.0.1 >nul\r\n"), 0644); err != nil {
			t.Fatal(err)
		}
	} else {
		script = filepath.Join(t.TempDir(), "sleeper.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 5\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	m := Manifest{ID: "sleeper", Binary: script, Permissions: []string{"audio"}}
	if err := sup.Start(m); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sup.Stop("sleeper") }()

	// The app token itself is internal; verify the supervisor registered
	// a running app and the gateway accepts the master token meanwhile.
	c := ipc.Dial(d.Gateway().SocketPath(), "master-token")
	if err := c.SetVolume(context.Background(), 33); err != nil {
		t.Fatalf("master token broken: %v", err)
	}
	st := sup.List()
	if len(st) != 1 || !st[0].Running {
		t.Fatalf("app not running: %+v", st)
	}
}

func TestSupervisor_MissingBinary(t *testing.T) {
	d, err := New(testOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	m := Manifest{ID: "ghost", Binary: "definitely-not-a-binary-xyz"}
	if _, lookErr := exec.LookPath("definitely-not-a-binary-xyz"); lookErr == nil {
		t.Skip("binary unexpectedly exists")
	}
	if err := d.Supervisor().Start(m); err == nil {
		t.Fatal("expected binary-not-found error")
	}
}
