package midi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestStation_DisplayUnsupportedWhenSysfsAbsent(t *testing.T) {
	st, err := New(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	st.(*station).led.sysfsRoot = tmp
	st.(*station).display.SysfsRoot = tmp
	defer func() { _ = st.Close() }()

	if st.Display().IsAvailable() {
		t.Fatal("clock display without sysfs nodes must report unavailable")
	}
	if err := st.Display().SetText("12:00"); err != hal.ErrUnsupported {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
	if err := st.Display().Clear(); err != hal.ErrUnsupported {
		t.Fatalf("expected ErrUnsupported from Clear, got %v", err)
	}
}

func TestClockDisplay_RenderAndClear(t *testing.T) {
	written := make(map[string]string)
	d := newClockDisplay(nil)
	d.WriteNode = func(node, value string) error {
		written[node] = value
		return nil
	}
	if _, ok := any(d).(*common.SegmentClock); !ok {
		t.Fatal("clockDisplay must back onto shared common.SegmentClock")
	}
	if !d.IsAvailable() {
		t.Fatal("expected IsAvailable true when writer is configured")
	}

	if err := d.SetText("12:34"); err != nil {
		t.Fatalf("SetText(12:34): %v", err)
	}
	if written["cucumber:white:clock-b1"] != "255" || written["cucumber:white:clock-c1"] != "255" || written["cucumber:white:clock-a1"] != "0" {
		t.Fatalf("unexpected digit 1 segments for '1': b1=%s c1=%s a1=%s",
			written["cucumber:white:clock-b1"], written["cucumber:white:clock-c1"], written["cucumber:white:clock-a1"])
	}
	if written["cucumber:white:clock-g2"] != "255" || written["cucumber:white:clock-c2"] != "0" {
		t.Fatalf("unexpected digit 2 segments for '2': g2=%s c2=%s",
			written["cucumber:white:clock-g2"], written["cucumber:white:clock-c2"])
	}
	if written["cucumber:white:clock-p3"] != "255" || written["cucumber:white:clock-q3"] != "255" {
		t.Fatalf("expected colon p3/q3=255, got p3=%s q3=%s",
			written["cucumber:white:clock-p3"], written["cucumber:white:clock-q3"])
	}
	if written["cucumber:white:clock-deg"] != "0" {
		t.Fatalf("expected deg=0 for 12:34, got %s", written["cucumber:white:clock-deg"])
	}

	if err := d.SetText("-15°"); err != nil {
		t.Fatalf("SetText(-15°): %v", err)
	}
	if written["cucumber:white:clock-g2"] != "255" || written["cucumber:white:clock-a2"] != "0" || written["cucumber:white:clock-deg"] != "255" {
		t.Fatalf("unexpected -15° rendering: g2=%s a2=%s deg=%s",
			written["cucumber:white:clock-g2"], written["cucumber:white:clock-a2"], written["cucumber:white:clock-deg"])
	}

	if err := d.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if written["cucumber:white:clock-p3"] != "0" || written["cucumber:white:clock-deg"] != "0" || written["cucumber:white:clock-b1"] != "0" {
		t.Fatalf("expected all cleared to 0, got p3=%s deg=%s b1=%s",
			written["cucumber:white:clock-p3"], written["cucumber:white:clock-deg"], written["cucumber:white:clock-b1"])
	}
}

func TestStation_CapabilitiesAndAudioConfig(t *testing.T) {
	inputRoot := t.TempDir()
	for _, dev := range []struct{ ev, name string }{{"event2", "awinic_sar"}, {"event3", "mute"}} {
		p := filepath.Join(inputRoot, dev.ev, "device")
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "name"), []byte(dev.name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	st, err := newStation(testOptions(), inputRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	caps := st.Capabilities().Normalize()
	for _, want := range []string{
		capability.FeatureAudioRawCap,
		capability.FeatureAudioAEC,
		capability.FeatureAudioMicGain,
		capability.FeatureInputBtns,
		capability.FeatureInputMicSw,
		capability.FeatureDisplayText,
	} {
		if !caps.Has(want) {
			t.Errorf("missing expected capability %q", want)
		}
	}

	mc, ok := st.Audio().(hal.MultichannelAudioController)
	if !ok {
		t.Fatal("audio must implement hal.MultichannelAudioController")
	}
	if !mc.AECReferenceAvailable() {
		t.Fatal("expected AECReferenceAvailable true on midi")
	}
	mg, ok := st.Audio().(hal.MicrophoneGainController)
	if !ok {
		t.Fatal("audio must implement hal.MicrophoneGainController")
	}
	if err := mg.SetMicrophoneGain(context.Background(), 999); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("expected out-of-range gain error for 999, got %v", err)
	}
	if _, err := mg.GetMicrophoneGain(context.Background()); err == nil || err == hal.ErrUnsupported {
		t.Fatalf("expected unset/error (not ErrUnsupported) before SetMicrophoneGain, got %v", err)
	}
	if got := st.input.Count(); got != 2 {
		t.Fatalf("expected 2 resolved evdev listeners, got %d", got)
	}
}
