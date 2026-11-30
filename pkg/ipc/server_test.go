package ipc

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/version"
)

const testToken = "test-master-token"

func newTestGateway(t *testing.T) (*Gateway, *hal.MockStationHAL, string) {
	t.Helper()
	h := hal.NewMockStationHAL("", "", "")
	dir, err := os.MkdirTemp(os.TempDir(), "yi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	g, err := NewGateway(h, capability.Device{
		Model:    "mock-station",
		Platform: "generic",
		Features: []string{capability.FeatureLEDRGB, capability.FeatureAudioVolume, capability.FeatureInputBtns},
	}, Options{SocketPath: socket, MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(context.Background())
	g.AttachBus(bus)
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = g.Close(context.Background())
		_ = bus.Close()
	})
	return g, h, socket
}

func testClient(socket string) *Client {
	return Dial(socket, testToken)
}

func TestGateway_DeviceAndStats(t *testing.T) {
	_, h, socket := newTestGateway(t)
	c := testClient(socket)

	d, err := c.Device(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d.Model != "mock-station" || d.APIVersion != capability.APIVersion {
		t.Fatalf("unexpected device: %+v", d)
	}
	if !d.Has(capability.FeatureLEDRGB) {
		t.Fatal("led.rgb capability missing")
	}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	ver, err := c.Version(context.Background())
	if err != nil {
		t.Fatalf("Version failed: %v", err)
	}
	if ver.SDKVersion != version.SDK || ver.IPCProtocolVersion != ProtocolVersion || ver.CapabilityAPIVersion != capability.APIVersion {
		t.Fatalf("unexpected gateway version info: %+v", ver)
	}
	if hasLED, err := c.HasFeature(context.Background(), capability.FeatureLEDRGB); err != nil || !hasLED {
		t.Fatalf("HasFeature(led.rgb) = (%v, %v)", hasLED, err)
	}

	_, _ = h, socket
	stats, err := c.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.CPUArch == "" || stats.NumCPU == 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestGateway_LEDAuthAndWrite(t *testing.T) {
	g, h, socket := newTestGateway(t)
	anon := Dial(socket, "")

	if err := anon.SetRGB(context.Background(), 1, 2, 3); err == nil {
		t.Fatal("expected unauthorized")
	}
	c := testClient(socket)
	if err := c.SetRGB(context.Background(), 10, 20, 30); err != nil {
		t.Fatal(err)
	}
	if r, gg, b := h.LED().(*hal.MockLedController).GetRGB(); r != 10 || gg != 20 || b != 30 {
		t.Fatalf("LED state incorrect: %d %d %d", r, gg, b)
	}

	// Addressable LED pixel and all-pixels tests
	if err := c.SetPixelRGB(context.Background(), 1, 100, 150, 200); err != nil {
		t.Fatalf("SetPixelRGB error: %v", err)
	}
	if r, gg, b := h.LED().(*hal.MockLedController).GetPixelRGB(1); r != 100 || gg != 150 || b != 200 {
		t.Fatalf("Pixel 1 state incorrect: %d %d %d", r, gg, b)
	}
	if err := c.SetAllRGB(context.Background(), [][3]uint8{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}}); err != nil {
		t.Fatalf("SetAllRGB error: %v", err)
	}
	if r, gg, b := h.LED().(*hal.MockLedController).GetPixelRGB(2); r != 7 || gg != 8 || b != 9 {
		t.Fatalf("Pixel 2 state incorrect: %d %d %d", r, gg, b)
	}

	// Invalid RGB rejected by the server-side range check.
	resp, err := c.do(context.Background(), http.MethodPost, "/v1/led/rgb", `{"r":999,"g":0,"b":0}`)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}

	if err := c.SetState(context.Background(), "listening"); err != nil {
		t.Fatal(err)
	}
	ledInfo, err := c.LEDInfo(context.Background())
	if err != nil {
		t.Fatalf("LEDInfo error: %v", err)
	}
	if !ledInfo.RGBAvailable || !ledInfo.Addressable || ledInfo.LEDCount <= 0 {
		t.Fatalf("unexpected LEDInfo on mock: %+v", ledInfo)
	}
	if err := c.StopLED(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = g
}

func TestGateway_LedPatternData(t *testing.T) {
	_, _, socket := newTestGateway(t)
	c := testClient(socket)
	ctx := context.Background()

	if err := c.PlayPatternData(ctx, "loop\nFF0000 20\n"); err != nil {
		t.Fatal(err)
	}
	// Let the animator write the first frame.
	time.Sleep(50 * time.Millisecond)

	if err := c.PlayPattern(ctx, "alice_listening"); err == nil {
		t.Fatal("expected unsupported pattern name on mock (no firmware player)")
	}
	if err := c.PlayPatternData(ctx, "garbage"); err == nil {
		t.Fatal("expected parse failure")
	}
	_ = c.StopLED(ctx)
}

func TestGateway_AudioVolumeAndMute(t *testing.T) {
	_, _, socket := newTestGateway(t)
	c := testClient(socket)
	ctx := context.Background()

	vol, err := c.Volume(ctx)
	if err != nil || vol != 50 {
		t.Fatalf("expected 50, got %d err %v", vol, err)
	}
	if err := c.SetVolume(ctx, 77); err != nil {
		t.Fatal(err)
	}
	if vol, _ := c.Volume(ctx); vol != 77 {
		t.Fatalf("expected 77, got %d", vol)
	}
	if err := c.SetVolume(ctx, -3); err == nil {
		t.Fatal("expected rejection")
	}
	if err := c.SetMuted(ctx, true); err != nil {
		t.Fatal(err)
	}
	if muted, _ := c.Muted(ctx); !muted {
		t.Fatal("expected muted")
	}
	if err := c.Chime(ctx, "activation"); err != nil {
		t.Fatal(err)
	}
	info, err := c.StreamInfo(ctx)
	if err != nil {
		t.Fatalf("StreamInfo error: %v", err)
	}
	if info.SampleRate != 48000 || info.Channels != 4 || info.Layout != hal.LayoutMics4Ch {
		t.Fatalf("unexpected stream info over IPC: %+v", info)
	}

	mg, err := c.MicGain(ctx)
	if err != nil {
		t.Fatalf("MicGain error: %v", err)
	}
	if mg.Known || mg.Min != 0 || mg.Max != 48 || mg.Source != string(hal.MicGainUnknown) {
		t.Fatalf("unexpected initial MicGain: %+v", mg)
	}
	if err := c.SetMicGain(ctx, 999); err == nil {
		t.Fatal("expected out-of-range mic gain rejection")
	}
	if err := c.SetMicGain(ctx, 24); err != nil {
		t.Fatalf("SetMicGain(24) error: %v", err)
	}
	mg, err = c.MicGain(ctx)
	if err != nil || !mg.Known || mg.Gain != 24 || mg.Source != string(hal.MicGainHardware) {
		t.Fatalf("expected known hardware mic gain 24, got %+v err %v", mg, err)
	}

	fmts, err := c.AudioFormats(ctx)
	if err != nil {
		t.Fatalf("AudioFormats error: %v", err)
	}
	if !fmts.PlaybackAvailable || !fmts.CaptureAvailable || !fmts.MicGainAvailable || !fmts.Multichannel || fmts.RawStreamInfo == nil {
		t.Fatalf("unexpected AudioFormats: %+v", fmts)
	}

	ledInfo, err := c.LEDInfo(ctx)
	if err != nil || !ledInfo.Addressable || ledInfo.LEDCount != 3 {
		t.Fatalf("unexpected LEDInfo: %+v err=%v", ledInfo, err)
	}
	if err := c.SetPixelRGB(ctx, 1, 12, 34, 56); err != nil {
		t.Fatalf("SetPixelRGB: %v", err)
	}
	if err := c.SetPixelRGB(ctx, 99, 1, 2, 3); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("expected 400 on out-of-range pixel, got %v", err)
	}
	if err := c.SetAllRGB(ctx, [][3]uint8{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}}); err != nil {
		t.Fatalf("SetAllRGB: %v", err)
	}
	if err := c.SetAllRGB(ctx, [][3]uint8{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}, {10, 11, 12}}); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("expected 400 on oversized SetAllRGB, got %v", err)
	}
}

func TestGateway_Display(t *testing.T) {
	_, h, socket := newTestGateway(t)
	c := testClient(socket)
	ctx := context.Background()
	avail, err := c.DisplayAvailable(ctx)
	if err != nil || !avail {
		t.Fatalf("expected DisplayAvailable=true err=nil, got avail=%v err=%v", avail, err)
	}
	if err := c.DisplayText(ctx, "12:34"); err != nil {
		t.Fatal(err)
	}
	if got := h.Display().(*hal.MockDisplayController).GetText(); got != "12:34" {
		t.Fatalf("expected display text '12:34', got %q", got)
	}
	if err := c.DisplayClear(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.Display().(*hal.MockDisplayController).GetText(); got != "" {
		t.Fatalf("expected cleared display text '', got %q", got)
	}
}

type unknownMicMuteHAL struct {
	hal.StationHAL
	in hal.InputController
}

func (u *unknownMicMuteHAL) Input() hal.InputController { return u.in }

type basicInputOnly struct{}

func (b *basicInputOnly) Events() <-chan hal.InputEvent { return nil }
func (b *basicInputOnly) IsMicMuted() bool              { return false }
func (b *basicInputOnly) Close()                        {}

func TestGateway_InputMicMute(t *testing.T) {
	_, h, socket := newTestGateway(t)
	c := testClient(socket)
	ctx := context.Background()

	muted, known, err := c.MicMute(ctx)
	if err != nil {
		t.Fatalf("MicMute error: %v", err)
	}
	if !known || muted {
		t.Fatalf("expected muted=false known=true on mock, got muted=%v known=%v", muted, known)
	}

	h.Input().(*hal.MockInputController).SetMicMuted(true)
	muted, known, err = c.MicMute(ctx)
	if err != nil {
		t.Fatalf("MicMute error: %v", err)
	}
	if !known || !muted {
		t.Fatalf("expected muted=true known=true after SetMicMuted(true), got muted=%v known=%v", muted, known)
	}

	// Hardware without hal.MicMuteStateController must report known=false (never fake unmuted).
	base := hal.NewMockStationHAL("lite", "yandexmicro", "Station Lite")
	defer base.Close()
	sock2 := filepath.Join(t.TempDir(), "yass2.sock")
	gw2, err := NewGateway(&unknownMicMuteHAL{StationHAL: base, in: &basicInputOnly{}}, capability.Device{
		Model:    "mock-station",
		Platform: "generic",
	}, Options{
		SocketPath:  sock2,
		MasterToken: "master-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := gw2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw2.Close(context.Background()) })

	c2 := Dial(sock2, "master-secret")
	muted, known, err = c2.MicMute(ctx)
	if err != nil {
		t.Fatalf("MicMute error on basic input: %v", err)
	}
	if known || muted {
		t.Fatalf("expected muted=false known=false when MicMuteStateController absent, got muted=%v known=%v", muted, known)
	}
}

func TestGateway_EventsStream(t *testing.T) {
	g, _, socket := newTestGateway(t)
	c := testClient(socket)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	evCh, errCh := c.Events(ctx)
	select {
	case ev := <-evCh:
		if ev.Type != "hello" {
			t.Fatalf("expected hello, got %q", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no hello event")
	}

	// Publishing on the bus must reach the stream.
	g.eventBus.Publish(events.Event{Type: events.TypeButton, Source: "test"})
	select {
	case ev := <-evCh:
		if ev.Type != events.TypeButton {
			t.Fatalf("unexpected event %q", ev.Type)
		}
	case err := <-errCh:
		t.Fatalf("stream error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("no event delivered")
	}
}

func TestGateway_AppTokenPermissions(t *testing.T) {
	g, _, socket := newTestGateway(t)
	g.RegisterToken("app-token", []Permission{PermLEDWrite})

	c := Dial(socket, "app-token")
	if err := c.SetRGB(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("granted perm failed: %v", err)
	}
	if err := c.SetVolume(context.Background(), 10); err == nil {
		t.Fatal("audio.write must be denied for led-only token")
	}
	if err := c.DisplayText(context.Background(), "x"); err == nil {
		t.Fatal("display.write must be denied for led-only token")
	}

	g.RevokeToken("app-token")
	if err := c.SetRGB(context.Background(), 1, 1, 1); err == nil {
		t.Fatal("revoked token must be rejected")
	}
}

func TestGateway_BodyLimits(t *testing.T) {
	_, _, socket := newTestGateway(t)
	c := Dial(socket, testToken)

	// A pattern payload beyond the 256 KiB route limit must be rejected.
	big := strings.Repeat("FF0000 10\n", 30000)
	if err := c.PlayPatternData(context.Background(), big); err == nil {
		t.Fatal("expected body limit rejection")
	}
}

func TestGateway_RefusesExistingSocket(t *testing.T) {
	_, _, socket := newTestGateway(t)
	dir := filepath.Dir(socket)
	g2, err := NewGateway(hal.NewMockStationHAL("", "", ""), capability.Device{}, Options{
		SocketPath:  socket,
		MasterToken: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Close(context.Background())
	if err := g2.Start(); err == nil {
		t.Fatal("expected refusal to reuse an existing socket")
	}
	_ = dir
}

func TestGateway_SocketPermissions(t *testing.T) {
	_, _, socket := newTestGateway(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX socket permissions are not enforced on Windows")
	}
	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 socket permissions, got %v", info.Mode().Perm())
	}
}

func TestGateway_HTTPSmoke(t *testing.T) {
	_, _, socket := newTestGateway(t)
	raw := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}},
	}
	req, _ := http.NewRequest(http.MethodGet, "http://unix/v1/device", nil)
	resp, err := raw.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	body := bufio.NewReader(resp.Body)
	line, _ := body.ReadString('\n')
	if !strings.Contains(line, "mock-station") {
		t.Fatalf("unexpected body: %s", line)
	}
}

func TestGateway_ExtendedStateEndpoints(t *testing.T) {
	_, h, socket := newTestGateway(t)
	c := testClient(socket)

	if err := h.Audio().SetVolume(42); err != nil {
		t.Fatal(err)
	}
	if err := h.Audio().SetMuted(true); err != nil {
		t.Fatal(err)
	}
	h.Input().(*hal.MockInputController).SetMicMuted(true)

	as, err := c.AudioState(context.Background())
	if err != nil {
		t.Fatalf("AudioState: %v", err)
	}
	if !as.PlaybackAvailable || !as.CaptureAvailable || !as.VolumeKnown || as.Volume != 42 || !as.MuteKnown || !as.Muted {
		t.Fatalf("unexpected AudioState: %+v", as)
	}

	di, err := c.DisplayInfo(context.Background())
	if err != nil {
		t.Fatalf("DisplayInfo: %v", err)
	}
	if di.Kind != "mock" || di.Chars != 4 {
		t.Fatalf("unexpected DisplayInfo: %+v", di)
	}

	is, err := c.InputState(context.Background())
	if err != nil {
		t.Fatalf("InputState: %v", err)
	}
	if !is.MicMuted || !is.MicMuteKnown || !is.ButtonsAvailable {
		t.Fatalf("unexpected InputState: %+v", is)
	}
}

func TestGateway_GatedAudioCapturePermissionsAndMicMute(t *testing.T) {
	h := hal.NewMockStationHAL("", "", "")
	dir, err := os.MkdirTemp(os.TempDir(), "yi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// 1. Default AllowAudioCapture=false must reject even MasterToken with 403.
	sockDenied := filepath.Join(dir, "d")
	gDenied, err := NewGateway(h, capability.Device{
		Model:    "mock-station",
		Features: []string{capability.FeatureAudioCap, capability.FeatureInputMicSw},
	}, Options{SocketPath: sockDenied, MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := gDenied.Start(); err != nil {
		t.Fatal(err)
	}
	defer gDenied.Close(context.Background())

	cDenied := Dial(sockDenied, testToken)
	if _, err := cDenied.StartCapture(context.Background(), 16000, 1); err == nil {
		t.Fatal("expected capture denied when AllowAudioCapture is false")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got %v", err)
	}

	// 2. Explicit AllowAudioCapture=true enforces PermAudioCapture + unmuted hardware mic + single stream.
	sockOK := filepath.Join(dir, "o")
	gOK, err := NewGateway(h, capability.Device{
		Model:    "mock-station",
		Features: []string{capability.FeatureAudioCap, capability.FeatureInputMicSw},
	}, Options{SocketPath: sockOK, MasterToken: testToken, AllowAudioCapture: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := gOK.Start(); err != nil {
		t.Fatal(err)
	}
	defer gOK.Close(context.Background())

	gOK.RegisterToken("no-cap", []Permission{PermLEDWrite})
	cNoPerm := Dial(sockOK, "no-cap")
	if _, err := cNoPerm.StartCapture(context.Background(), 16000, 1); err == nil {
		t.Fatal("expected unauthorized for token without audio.capture")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %v", err)
	}

	gOK.RegisterToken("cap-tok", []Permission{PermAudioCapture})
	cPerm := Dial(sockOK, "cap-tok")

	// Hardware mic muted -> 403 Forbidden.
	in := h.Input().(*hal.MockInputController)
	in.SetMicMuted(true)
	if _, err := cPerm.StartCapture(context.Background(), 16000, 1); err == nil {
		t.Fatal("expected capture denied while mic is muted")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden on muted mic, got %v", err)
	}

	// Unmuted -> streams PCM bytes cleanly; concurrent second stream -> 409 Conflict.
	in.SetMicMuted(false)
	pr, pw := io.Pipe()
	h.Audio().(*hal.MockAudioController).SetCaptureReader(pr)
	defer pw.Close()

	stream, err := cPerm.StartCapture(context.Background(), 16000, 1)
	if err != nil {
		t.Fatalf("StartCapture unmuted failed: %v", err)
	}
	defer stream.Close()

	wantPCM := []byte{0x11, 0x22, 0x33, 0x44}
	go func() {
		_, _ = pw.Write(wantPCM)
	}()
	buf := make([]byte, 16)
	n, err := io.ReadAtLeast(stream, buf, len(wantPCM))
	if err != nil || !bytes.Equal(buf[:n], wantPCM) {
		t.Fatalf("read capture = %x err=%v, want %x", buf[:n], err, wantPCM)
	}

	if _, err := Dial(sockOK, testToken).StartCapture(context.Background(), 16000, 1); err == nil {
		t.Fatal("expected 409 Conflict for concurrent capture stream")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusConflict {
		t.Fatalf("expected 409 Conflict, got %v", err)
	}

	// Switching mic mute ON mid-stream tears down active capture.
	in.SetMicMuted(true)
	done := make(chan error, 1)
	go func() {
		tmp := make([]byte, 32)
		for {
			_, rErr := stream.Read(tmp)
			if rErr != nil {
				done <- rErr
				return
			}
		}
	}()
	select {
	case err := <-done:
		if err == nil && !errors.Is(err, io.EOF) {
			t.Logf("capture stopped cleanly with %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for capture teardown after mic mute toggle")
	}
}

func TestGateway_AudioCaptureFailClosedWithoutMicSwitchCapAndRevocation(t *testing.T) {
	ctx := context.Background()
	dir, err := os.MkdirTemp(os.TempDir(), "yi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// 1. Legacy InputController without MicMuteStateController and without
	// FeatureInputMicSw must fail closed (403) and inputState must not fake known=true.
	base := hal.NewMockStationHAL("", "", "")
	defer base.Close()
	sockLegacy := filepath.Join(dir, "l.sock")
	gLegacy, err := NewGateway(&unknownMicMuteHAL{StationHAL: base, in: &basicInputOnly{}}, capability.Device{
		Model:    "mock-station",
		Features: []string{capability.FeatureAudioCap}, // Note: FeatureInputMicSw intentionally absent!
	}, Options{SocketPath: sockLegacy, MasterToken: testToken, AllowAudioCapture: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := gLegacy.Start(); err != nil {
		t.Fatal(err)
	}
	defer gLegacy.Close(ctx)

	cLegacy := Dial(sockLegacy, testToken)
	if is, err := cLegacy.InputState(ctx); err != nil {
		t.Fatalf("InputState: %v", err)
	} else if is.MicMuteKnown {
		t.Fatalf("legacy input without MicMuteStateController must not report MicMuteKnown=true: %+v", is)
	}
	if _, err := cLegacy.StartCapture(ctx, 16000, 1); err == nil {
		t.Fatal("expected 403 Forbidden for legacy input without confirmed unmuted state")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got %v", err)
	}

	// 2. Without FeatureInputMicSw: unknown mute blocks capture unless driver explicitly confirms no switch.
	h := hal.NewMockStationHAL("", "", "")
	defer h.Close()
	in := h.Input().(*hal.MockInputController)
	in.SetMicMuteKnown(false)

	sockNoCap := filepath.Join(dir, "n.sock")
	gNoCap, err := NewGateway(h, capability.Device{
		Model:    "mock-station",
		Features: []string{capability.FeatureAudioCap},
	}, Options{SocketPath: sockNoCap, MasterToken: testToken, AllowAudioCapture: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := gNoCap.Start(); err != nil {
		t.Fatal(err)
	}
	defer gNoCap.Close(ctx)

	gNoCap.RegisterToken("cap-tok", []Permission{PermAudioCapture})
	cTok := Dial(sockNoCap, "cap-tok")
	if _, err := cTok.StartCapture(ctx, 16000, 1); err == nil {
		t.Fatal("expected unknown mute state to block capture even without FeatureInputMicSw")
	} else if apiErr, ok := err.(*APIError); !ok || apiErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got %v", err)
	}

	// Explicit driver confirmation of no hardware mute switch allows capture (when unmuted).
	in.SetMicSwitchConfirmedAbsent(true)
	in.SetMicMuteKnown(true)
	in.SetMicMuted(false)

	pr1, pw1 := io.Pipe()
	h.Audio().(*hal.MockAudioController).SetCaptureReader(pr1)
	defer pw1.Close()

	stream1, err := cTok.StartCapture(ctx, 16000, 1)
	if err != nil {
		t.Fatalf("StartCapture allowed without switch: %v", err)
	}
	go func() { _, _ = pw1.Write([]byte{0x01, 0x02, 0x03, 0x04}) }()
	first := make([]byte, 4)
	if _, err := io.ReadFull(stream1, first); err != nil {
		t.Fatalf("ReadFull initial PCM: %v", err)
	}

	// Token revocation tears down stream promptly even while capture is open,
	// releases captureActive, and blocks re-open with 401.
	gNoCap.RevokeToken("cap-tok")
	revokedDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			_, rErr := stream1.Read(buf)
			if rErr != nil {
				revokedDone <- rErr
				return
			}
		}
	}()
	select {
	case <-revokedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for capture stop after token revocation")
	}
	_ = stream1.Close()

	if _, err := cTok.StartCapture(ctx, 16000, 1); err == nil {
		t.Fatal("expected revoked token to fail")
	}

	// 3. Unknown mute mid-stream tears down active capture even without FeatureInputMicSw,
	// and releases captureActive so subsequent confirmed-unmuted capture works.
	in.SetMicSwitchConfirmedAbsent(false)
	pr2, pw2 := io.Pipe()
	h.Audio().(*hal.MockAudioController).SetCaptureReader(pr2)
	defer pw2.Close()

	cMaster := Dial(sockNoCap, testToken)
	stream2, err := cMaster.StartCapture(ctx, 16000, 1)
	if err != nil {
		t.Fatalf("StartCapture master after revocation release: %v", err)
	}
	go func() { _, _ = pw2.Write([]byte{0xAA, 0xBB}) }()
	two := make([]byte, 2)
	if _, err := io.ReadFull(stream2, two); err != nil {
		t.Fatalf("ReadFull stream2: %v", err)
	}

	in.SetMicMuteKnown(false)
	muteDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			_, rErr := stream2.Read(buf)
			if rErr != nil {
				muteDone <- rErr
				return
			}
		}
	}()
	select {
	case <-muteDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for capture teardown when mute became unknown without FeatureInputMicSw")
	}
	_ = stream2.Close()

	// 4. Context cancel while blocked in Read unblocks stream and frees captureActive.
	in.SetMicMuteKnown(true)
	in.SetMicMuted(false)
	pr3, pw3 := io.Pipe()
	h.Audio().(*hal.MockAudioController).SetCaptureReader(pr3)
	defer pw3.Close()

	reqCtx, reqCancel := context.WithCancel(ctx)
	stream3, err := cMaster.StartCapture(reqCtx, 16000, 1)
	if err != nil {
		t.Fatalf("StartCapture stream3: %v", err)
	}
	reqCancel()
	_ = stream3.Close()

	// Verify captureActive was released: immediately able to start next capture.
	pr4, pw4 := io.Pipe()
	h.Audio().(*hal.MockAudioController).SetCaptureReader(pr4)
	defer pw4.Close()
	var stream4 io.ReadCloser
	deadline := time.Now().Add(2 * time.Second)
	for {
		stream4, err = cMaster.StartCapture(ctx, 16000, 1)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("captureActive remained stuck after previous teardown: %v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = stream4.Close()
}

type failingReadbackHAL struct {
	hal.StationHAL
	audio hal.AudioController
}

func (h *failingReadbackHAL) Audio() hal.AudioController { return h.audio }

type failingReadbackAudio struct {
	hal.AudioController
	setErr    error
	isMuted   bool
	isErr     error
	mode      hal.MuteMode
	hasStatus bool
}

func (a *failingReadbackAudio) SetMuted(bool) error    { return a.setErr }
func (a *failingReadbackAudio) IsMuted() (bool, error) { return a.isMuted, a.isErr }
func (a *failingReadbackAudio) MuteStatus() hal.MuteState {
	return hal.MuteState{Muted: a.isMuted, Known: a.isErr == nil, Mode: a.mode}
}

func TestGateway_AudioSetMuteVerification(t *testing.T) {
	baseHAL := hal.NewMockStationHAL("", "", "")
	ctx := context.Background()

	// 1. SetMuted returns nil, but IsMuted disagrees (stays false) -> non-2xx error!
	dir1, err := os.MkdirTemp(os.TempDir(), "ym-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir1) })

	badAudio := &failingReadbackAudio{
		AudioController: baseHAL.Audio(),
		setErr:          nil,
		isMuted:         false,
	}
	sock1 := filepath.Join(dir1, "s")
	gw1, err := NewGateway(&failingReadbackHAL{StationHAL: baseHAL, audio: badAudio}, capability.Device{Model: "mock"}, Options{SocketPath: sock1, MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := gw1.Start(); err != nil {
		t.Fatal(err)
	}
	defer gw1.Close(ctx)

	c1 := Dial(sock1, testToken)
	if err := c1.SetMuted(ctx, true); err == nil {
		t.Fatal("expected /v1/audio/mute failure when IsMuted disagrees after SetMuted")
	}

	// 2. Readback error after SetMuted -> non-2xx error!
	badAudio.isErr = errors.New("readback bus error")
	if err := c1.SetMuted(ctx, true); err == nil {
		t.Fatal("expected /v1/audio/mute failure when IsMuted returns error")
	}

	// 3. Verified mismatch error from HAL -> non-2xx error!
	badAudio.setErr = hal.ErrMuteUnverified
	if err := c1.SetMuted(ctx, true); err == nil {
		t.Fatal("expected /v1/audio/mute failure on ErrMuteUnverified")
	}
}

func TestGateway_BatteryStats(t *testing.T) {
	_, h, socket := newTestGateway(t)
	pct := 64
	h.System().(*hal.MockSystemController).SetStats(hal.SystemStats{
		UptimeSec: 120,
		CPUArch:   "arm",
		NumCPU:    4,
		OS:        "linux",
		Battery: &hal.BatteryStats{
			CapacityPercent: &pct,
			Status:          "Discharging",
		},
	})

	c := testClient(socket)
	stats, err := c.Stats(context.Background())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.Battery == nil || stats.Battery.CapacityPercent == nil || *stats.Battery.CapacityPercent != 64 || stats.Battery.Status != "Discharging" {
		t.Fatalf("unexpected BatteryStats over IPC: %+v", stats.Battery)
	}
}
