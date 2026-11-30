package yass_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"testing"
	"time"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/ipc"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/version"
)

func TestVersionConsistency(t *testing.T) {
	raw, err := os.ReadFile("VERSION")
	if err != nil {
		t.Fatalf("read yass VERSION: %v", err)
	}
	fileVer := strings.TrimSpace(string(raw))
	if fileVer == "" || yass.Version != fileVer {
		t.Fatalf("VERSION file %q != yass.Version %q", fileVer, yass.Version)
	}
	info := yass.BuildVersionInfo()
	if info.SDKVersion != yass.Version || info.CapabilityAPIVersion != capability.APIVersion || info.IPCProtocolVersion != version.IPCProtocol {
		t.Fatalf("unexpected BuildVersionInfo: %+v", info)
	}
}

func TestOpenMock(t *testing.T) {
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close() }()

	if inst.HAL() == nil {
		t.Fatal("HAL is nil")
	}
	caps := inst.Capabilities()
	if caps.Model != "mock-station" {
		t.Fatalf("unexpected model: %s", caps.Model)
	}
	if !inst.Has(capability.FeatureLEDRGB) || inst.Has("nonexistent.feature") {
		t.Fatal("Has is inconsistent with capabilities")
	}

	// Hardware calls through the facade (adapter-wrapped controllers).
	if err := inst.HAL().LED().SetRGB(9, 8, 7); err != nil {
		t.Fatal(err)
	}
	if addr, ok := inst.HAL().LED().(hal.AddressableLED); ok {
		if addr.LEDCount() <= 0 {
			t.Fatal("expected positive LEDCount")
		}
		if err := addr.SetPixelRGB(0, 1, 2, 3); err != nil {
			t.Fatal(err)
		}
		if err := addr.SetAllRGB([][3]uint8{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}}); err != nil {
			t.Fatal(err)
		}
		if err := addr.SetAllRGB([][3]uint8{{1, 2, 3}}); err == nil {
			t.Fatal("expected error on invalid color slice length")
		}
	}
	if err := inst.HAL().LED().Stop(); err != nil {
		t.Fatal(err)
	}
	if err := inst.HAL().Display().SetText("12:00"); err != nil {
		t.Fatal(err)
	}
	if vol, err := inst.HAL().Audio().Volume(); err != nil || vol != 50 {
		t.Fatalf("unexpected volume %d err %v", vol, err)
	}

	// Events bus and input hub are wired.
	sub, err := inst.Events().Subscribe(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
}

func TestOpenMock_PluginAndGateway(t *testing.T) {
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close() }()

	mgr := inst.Plugins(nil)
	if mgr == nil {
		t.Fatal("plugin manager is nil")
	}

	g, err := inst.Gateway("", "")
	if err == nil {
		t.Fatal("empty socket path must be rejected")
	}

	socket := rootSocket(t)
	g, err = inst.Gateway(socket, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.Close(); err != nil {
		t.Fatal(err)
	}
	_ = inst.Close()
}

func rootSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "yr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func TestRootInputFanoutToLibraryAndIPC(t *testing.T) {
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()
	sub, err := inst.Events().Subscribe(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	hubSub, err := inst.InputHub().Subscribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer hubSub.Close()
	g, err := inst.Gateway(rootSocket(t), "tok")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(context.Background())
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c := ipc.Dial(g.SocketPath(), "tok")
	first, firstErr := c.Events(ctx)
	second, secondErr := c.Events(ctx)
	for _, ch := range []<-chan ipc.Event{first, second} {
		select {
		case ev := <-ch:
			if ev.Type != "hello" {
				t.Fatalf("expected hello: %+v", ev)
			}
		case <-ctx.Done():
			t.Fatal("no hello")
		}
	}
	want := hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true}
	inst.HAL().Input().(*hal.MockInputController).Emit(want)
	select {
	case ev := <-hubSub.Events:
		if ev != want {
			t.Fatalf("hub: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("hub missed input")
	}
	select {
	case ev := <-sub.Events:
		if ev.Type != events.TypeButton || ev.Data != want {
			t.Fatalf("bus: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("bus missed input")
	}
	for _, ch := range []<-chan ipc.Event{first, second} {
		select {
		case ev := <-ch:
			if ev.Type != events.TypeButton {
				t.Fatalf("IPC: %+v", ev)
			}
		case <-ctx.Done():
			t.Fatal("IPC missed input")
		}
	}
	cancel()
	for _, ch := range []<-chan error{firstErr, secondErr} {
		select {
		case err, ok := <-ch:
			if ok {
				t.Fatalf("unexpected stream error: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("error channel not closed")
		}
	}
}

func TestEventsDelivery(t *testing.T) {
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close() }()

	sub, err := inst.Events().Subscribe(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	inst.Events().Publish(events.Event{Type: "test.event"})
	select {
	case ev := <-sub.Events:
		if ev.Type != "test.event" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("event not delivered")
	}
}

func TestOpenContext(t *testing.T) {
	// Already canceled context should fail immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := yass.OpenContext(ctx, yass.Options{Mock: true}); err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Active context should succeed.
	inst, err := yass.OpenContext(context.Background(), yass.Options{Mock: true})
	if err != nil {
		t.Fatalf("OpenContext failed: %v", err)
	}
	defer inst.Close()
	if inst.Capabilities().Model != "mock-station" {
		t.Fatalf("unexpected model: %s", inst.Capabilities().Model)
	}
}
