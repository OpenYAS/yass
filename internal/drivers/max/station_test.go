package max

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"github.com/OpenYAS/yass/pkg/led"

	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestLedRing_FbFrame(t *testing.T) {
	var frames [][]byte
	l := &ledRing{
		lg: log.New(io.Discard, "", 0),
		writeFB: func(frame []byte) error {
			cp := make([]byte, len(frame))
			copy(cp, frame)
			frames = append(frames, cp)
			return nil
		},
	}
	if !l.hasFB() {
		t.Fatal("expected hasFB true with hook")
	}

	if err := l.SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB: %v", err)
	}
	if len(frames) != 1 || len(frames[0]) != frameBytes {
		t.Fatalf("expected one %d-byte frame, got %d frames", frameBytes, len(frames))
	}
	// RGB888: px0 = (100,50,255), px23 = (100,50,255).
	f := frames[0]
	if f[0] != 100 || f[1] != 50 || f[2] != 255 {
		t.Fatalf("px0 mismatch: %v", f[:3])
	}
	if f[69] != 100 || f[70] != 50 || f[71] != 255 {
		t.Fatalf("px23 mismatch: %v", f[69:72])
	}
	if got := l.GetColor(); got != ([3]uint8{100, 50, 255}) {
		t.Fatalf("GetColor mismatch: %v", got)
	}

	// Named state maps to the shared palette.
	if err := l.SetState("muted"); err != nil {
		t.Fatal(err)
	}
	if last := frames[len(frames)-1]; last[0] != 255 || last[1] != 0 || last[2] != 0 {
		t.Fatalf("muted state color mismatch: %v", last[:3])
	}

	// Stop blanks the ring.
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	last := frames[len(frames)-1]
	if !bytes.Equal(last, make([]byte, frameBytes)) {
		t.Fatalf("Stop must write a black frame, got %v", last[:6])
	}
}

func TestLedRing_UnknownStateBlanks(t *testing.T) {
	l := &ledRing{lg: log.New(io.Discard, "", 0)}
	l.writeFB = func([]byte) error { return nil }
	if err := l.SetRGB(10, 20, 30); err != nil {
		t.Fatal(err)
	}
	if err := l.SetState("bogus"); err != nil {
		t.Fatal(err)
	}
	if got := l.GetColor(); got != ([3]uint8{0, 0, 0}) {
		t.Fatalf("unknown state must blank, got %v", got)
	}
}

func TestStation_ProfileAndWiring(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*station)
	s.led.fbPath = t.TempDir() + "/missing-fb"
	s.display = fbscreen.New(log.New(io.Discard, "", 0), fbscreen.Config{
		SysfsGraphicsRoot: t.TempDir(),
		DevRoots:          []string{t.TempDir()},
	})
	defer func() { _ = st.Close() }()

	if st.ID() != "station-max" || st.Platform() != "yandexmax" {
		t.Fatalf("identity mismatch: %s / %s", st.ID(), st.Platform())
	}
	caps := st.Capabilities().Normalize()
	if !caps.Has(capability.FeatureLEDRing) || !caps.Has(capability.FeatureInputBtns) ||
		!caps.Has(capability.FeatureInputMicSw) || !caps.Has(capability.FeatureDisplayText) ||
		!caps.Has(capability.FeatureAudioRawCap) || !caps.Has(capability.FeatureAudioAEC) {
		t.Fatalf("verified features must be claimed: %v", caps.Features)
	}
	if !caps.Has(capability.FeatureLEDRGB) {
		t.Fatal("fb5 ring supports arbitrary RGB")
	}

	if mc, ok := st.Audio().(hal.MultichannelAudioController); !ok {
		t.Fatal("max audio must implement hal.MultichannelAudioController")
	} else {
		info := mc.NativeStreamInfo()
		if info.SampleRate != 48000 || info.Channels != 7 || info.Layout != hal.LayoutMics7Ch {
			t.Fatalf("unexpected max NativeStreamInfo: %+v", info)
		}
		if !mc.AECReferenceAvailable() {
			t.Fatal("max AEC reference stream must be configured")
		}
	}

	// LED reports unavailable on hosts without fb5 (no fake error).
	if st.LED().RGBAvailable() {
		t.Fatal("on a host without /dev/graphics/fb5 the ring must be unavailable")
	}
	if err := st.LED().SetRGB(1, 2, 3); err != hal.ErrUnavailable {
		t.Fatalf("expected ErrUnavailable without fb5, got %v", err)
	}
	if st.Display().IsAvailable() {
		t.Fatal("dot-matrix must report unavailable when YNDX LED screen fb sysfs is absent")
	}
}

type shortFrameWriter struct{}

func (shortFrameWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }
func TestLedRingShortWriteAndLastSuccessfulColor(t *testing.T) {
	if err := writeFullFrame(shortFrameWriter{}, make([]byte, frameBytes)); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write: %v", err)
	}
	sentinel := errors.New("frame failed")
	fail := false
	l := &ledRing{writeFB: func([]byte) error {
		if fail {
			return sentinel
		}
		return nil
	}}
	if err := l.SetRGB(1, 2, 3); err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := l.SetRGB(4, 5, 6); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if got := l.GetColor(); got != ([3]uint8{1, 2, 3}) {
		t.Fatalf("failed frame cached: %v", got)
	}
	if err := l.Stop(); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if got := l.GetColor(); got != ([3]uint8{1, 2, 3}) {
		t.Fatalf("failed Stop cached: %v", got)
	}
}
func TestLedRingSharedPaletteAndIsolatedFramebuffer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "framebuffer")
	if err := os.WriteFile(path, make([]byte, frameBytes), 0600); err != nil {
		t.Fatal(err)
	}
	l := &ledRing{fbPath: path}
	for _, state := range []led.NamedState{led.StateIdle, led.StateListening, led.StateThinking, led.StateSpeaking, led.StateMuted, led.StateError, led.StateVolume, led.StateOff, "unknown"} {
		if err := l.SetState(state); err != nil {
			t.Fatal(err)
		}
		c, _ := led.StateColor(state)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, bytes.Repeat(c[:], ringPixels)) {
			t.Fatalf("%s frame %x", state, got)
		}
	}
}

func TestLedRing_AddressableFB5(t *testing.T) {
	var lastFrame []byte
	l := &ledRing{writeFB: func(frame []byte) error {
		lastFrame = append([]byte(nil), frame...)
		return nil
	}}
	var addr platform.AddressableLEDSubsystem = l
	if addr.LEDCount() != 24 {
		t.Fatalf("expected 24 LEDs on max fb5 ring, got %d", addr.LEDCount())
	}
	if err := addr.SetPixelRGB(24, 1, 2, 3); err == nil {
		t.Fatal("index >= 24 must fail")
	}
	if err := addr.SetPixelRGB(2, 10, 20, 30); err != nil {
		t.Fatalf("SetPixelRGB: %v", err)
	}
	if len(lastFrame) != frameBytes || lastFrame[6] != 10 || lastFrame[7] != 20 || lastFrame[8] != 30 {
		t.Fatalf("pixel 2 fb5 offset mismatch: len=%d slice=%v", len(lastFrame), lastFrame[6:9])
	}
	if err := addr.SetAllRGB(make([][3]uint8, 25)); err == nil {
		t.Fatal(">24 colors must fail")
	}
	if err := addr.SetAllRGB([][3]uint8{{7, 8, 9}}); err != nil {
		t.Fatalf("SetAllRGB: %v", err)
	}
	if lastFrame[0] != 7 || lastFrame[1] != 8 || lastFrame[2] != 9 || lastFrame[6] != 10 {
		t.Fatalf("SetAllRGB prefix unexpected overwrite: %v / %v", lastFrame[0:3], lastFrame[6:9])
	}
}
