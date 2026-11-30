// Package tests holds end-to-end integration tests for the yassd
// runtime: daemon startup in mock mode, IPC round-trips and event
// streaming through the public client.
package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/OpenYAS/yass/internal/runtime"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/ipc"
)

var socketSeq int

// shortSocket builds a short unique socket path: UNIX sockets are capped
// at ~108 bytes and Windows temp dirs get long.
func shortSocket() string {
	socketSeq++
	return filepath.Join(os.TempDir(), fmt.Sprintf("yassd-it-%d.sock", socketSeq))
}

// mockHAL reaches the raw mock HAL behind the daemon facade.
func mockHAL(d *runtime.Daemon) hal.StationHAL {
	type mockProvider interface{ MockHAL() hal.StationHAL }
	return d.Station().(mockProvider).MockHAL()
}

func newDaemon(t *testing.T) *runtime.Daemon {
	t.Helper()
	d, err := runtime.New(runtime.Options{
		Mock:        true,
		SocketPath:  shortSocket(),
		MasterToken: "it-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestDaemonEndToEnd(t *testing.T) {
	d := newDaemon(t)
	c := ipc.Dial(d.Gateway().SocketPath(), "it-token")
	ctx := context.Background()

	// Device info.
	dev, err := c.Device(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dev.Model != "mock-station" || !dev.Has(capability.FeatureLEDRGB) {
		t.Fatalf("unexpected device: %+v", dev)
	}

	// LED write round-trip verified through the raw mock state.
	if err := c.SetRGB(ctx, 1, 2, 3); err != nil {
		t.Fatal(err)
	}
	mockLED := mockHAL(d).LED().(*hal.MockLedController)
	if r, g, b := mockLED.GetRGB(); r != 1 || g != 2 || b != 3 {
		t.Fatalf("LED state mismatch: %d %d %d", r, g, b)
	}

	// Volume round-trip.
	if err := c.SetVolume(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if vol, err := c.Volume(ctx); err != nil || vol != 42 {
		t.Fatalf("volume mismatch: %d err %v", vol, err)
	}

	// System stats.
	if _, err := c.Stats(ctx); err != nil {
		t.Fatal(err)
	}

	// Display text on the mock (mock reports a display).
	if err := c.DisplayText(ctx, "12:00"); err != nil {
		t.Fatal(err)
	}
}

func TestDaemonEventsOverIPC(t *testing.T) {
	d := newDaemon(t)
	c := ipc.Dial(d.Gateway().SocketPath(), "it-token")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	evCh, errCh := c.Events(ctx)
	select {
	case ev := <-evCh:
		if ev.Type != "hello" {
			t.Fatalf("expected hello, got %q", ev.Type)
		}
	case err := <-errCh:
		t.Fatalf("stream error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("no hello")
	}

	// Hardware input events forwarded to the bus reach the IPC stream.
	mockInput := mockHAL(d).Input().(*hal.MockInputController)
	mockInput.Emit(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true})

	select {
	case ev := <-evCh:
		if ev.Type != events.TypeButton {
			t.Fatalf("unexpected event type %q", ev.Type)
		}
	case err := <-errCh:
		t.Fatalf("stream error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("button event not streamed")
	}
}

func TestDaemonShutdownReleasesSocket(t *testing.T) {
	sock := shortSocket()
	d, err := runtime.New(runtime.Options{Mock: true, SocketPath: sock, MasterToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	// After shutdown the socket must be free again.
	d2, err := runtime.New(runtime.Options{Mock: true, SocketPath: sock, MasterToken: "t"})
	if err != nil {
		t.Fatalf("reopen after close: %v", err)
	}
	if err := d2.Start(); err != nil {
		t.Fatalf("second daemon start: %v", err)
	}
	_ = d2.Close()
}
