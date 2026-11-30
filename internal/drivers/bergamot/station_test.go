package bergamot

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"runtime"
	"testing"

	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestStation_ProfileAndWiring(t *testing.T) {
	st, err := newStation(platform.Options{Logger: log.New(io.Discard, "", 0)}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.led.hasFunc = func() bool { return false }
	defer func() { _ = st.Close() }()

	if st.ID() != "station-mini-3" || st.Platform() != "bergamot" {
		t.Fatalf("identity mismatch: %s / %s", st.ID(), st.Platform())
	}
	caps := st.Capabilities().Normalize()
	if !caps.Has(capability.FeatureInputBtns) || !caps.Has(capability.FeatureLEDRGB) || !caps.Has(capability.FeatureDisplayText) {
		t.Fatalf("expected verified button, LED, and clock capabilities, got %v", caps.Features)
	}
	if caps.Has(capability.FeatureInputMicSw) {
		t.Fatal("mic mute state is unverified on bergamot")
	}
	if st.LED().RGBAvailable() || st.Display().IsAvailable() {
		t.Fatal("absent hardware nodes must report unavailable at runtime")
	}
}

func TestLedRing_FB0BGR888(t *testing.T) {
	var frame []byte
	ring := &fbRing{
		hasFunc: func() bool { return true },
		writeFB: func(b []byte) error {
			frame = append([]byte(nil), b...)
			return nil
		},
	}
	if ring.LEDCount() != 6 {
		t.Fatalf("expected 6 LEDs on bergamot, got %d", ring.LEDCount())
	}
	if err := ring.SetPixelRGB(1, 0x10, 0x20, 0x30); err != nil {
		t.Fatalf("SetPixelRGB failed: %v", err)
	}
	if len(frame) != 18 {
		t.Fatalf("expected 18-byte BGR888 frame, got %d", len(frame))
	}
	// Pixel 1 encoded as B, G, R per reverse-mini-3.md §3.
	if frame[3] != 0x30 || frame[4] != 0x20 || frame[5] != 0x10 {
		t.Fatalf("expected BGR pixel [0x30 0x20 0x10], got %x", frame[3:6])
	}
	if err := ring.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	for _, b := range frame {
		if b != 0 {
			t.Fatalf("Stop must blank active fb0 frame, got %x", frame)
		}
	}
}

func TestLedRingRejectsUnexpectedFramebuffer(t *testing.T) {
	ring := fbscreen.Info{
		ID: "logo", Width: 6, Height: 1, BitsPerPixel: 24, LineLength: 18,
		RedOffset: 16, GreenOffset: 8, BlueOffset: 0,
	}
	if !validRingLayout(ring) {
		t.Fatal("expected documented logo framebuffer layout to be accepted")
	}
	for name, change := range map[string]func(*fbscreen.Info){
		"identity": func(i *fbscreen.Info) { i.ID = "display" },
		"stride":   func(i *fbscreen.Info) { i.LineLength = 24 },
		"offset":   func(i *fbscreen.Info) { i.XOffset = 1 },
		"RGB":      func(i *fbscreen.Info) { i.RedOffset, i.BlueOffset = 0, 16 },
	} {
		t.Run(name, func(t *testing.T) {
			info := ring
			change(&info)
			if validRingLayout(info) {
				t.Fatal("unsafe framebuffer layout accepted")
			}
		})
	}
}

func TestTouchInput_Key582MapsToAction(t *testing.T) {
	evSize := 16
	switch runtime.GOARCH {
	case "arm64", "amd64", "riscv64", "loong64", "ppc64", "ppc64le", "s390x", "mips64", "mips64le":
		evSize = 24
	}
	raw := make([]byte, evSize)
	binary.LittleEndian.PutUint16(raw[evSize-8:evSize-6], 1)   // EV_KEY
	binary.LittleEndian.PutUint16(raw[evSize-6:evSize-4], 582) // KEY_VOICECOMMAND
	binary.LittleEndian.PutUint32(raw[evSize-4:], 1)

	events := make(chan hal.InputEvent, 4)
	pr, pw := io.Pipe()
	l := evdev.New(log.New(io.Discard, "", 0), "/dev/input/event1", events, nil,
		evdev.WithActionKey582(),
		evdev.WithOpener(func(string) (io.ReadCloser, error) { return pr, nil }),
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.Start(ctx)
	_, _ = pw.Write(raw)
	_ = pw.Close()
	ev := <-events
	l.Stop()
	if ev.Button != hal.ButtonAction || !ev.Pressed {
		t.Fatalf("bergamot EV_KEY 582 got (%q, pressed=%v), want (%q, true)", ev.Button, ev.Pressed, hal.ButtonAction)
	}
}
