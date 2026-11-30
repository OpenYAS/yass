package orion

import (
	"errors"
	"fmt"
	"io"
	"log"
	"testing"

	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestLedRing_SysfsDriver(t *testing.T) {
	written := make(map[string]string)
	l := &ledRing{
		writeNode: func(node, val string) error {
			written[node] = val
			return nil
		},
	}
	if !l.hasSysfs() {
		t.Fatal("expected hasSysfs to be true")
	}
	if l.LEDCount() != 36 {
		t.Fatalf("LEDCount=%d, want 36", l.LEDCount())
	}

	if err := l.SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}
	// 0-based ring0..ring35.
	if written["orion:red:ring0"] != "100" {
		t.Fatalf("ring0 red mismatch: %q", written["orion:red:ring0"])
	}
	if written["orion:blue:ring35"] != "255" {
		t.Fatalf("ring35 blue mismatch: %q", written["orion:blue:ring35"])
	}
	if _, ok := written["orion:red:ring36"]; ok {
		t.Fatal("ring36 must not exist (36 diodes, 0-based)")
	}
	if _, ok := written["orion:white:ring0"]; ok {
		t.Fatal("ring has no white channel (RGBW is ambilight only)")
	}
	if err := l.SetPixelRGB(2, 10, 20, 30); err != nil {
		t.Fatalf("SetPixelRGB: %v", err)
	}
	if written["orion:red:ring2"] != "10" || written["orion:green:ring2"] != "20" || written["orion:blue:ring2"] != "30" {
		t.Fatalf("SetPixelRGB mismatch on ring2: %v", written)
	}
	if err := l.SetPixelRGB(36, 1, 2, 3); err == nil {
		t.Fatal("expected out-of-range error for ring36")
	}
	if err := l.SetAllRGB([][3]uint8{{5, 6, 7}, {8, 9, 10}}); err != nil {
		t.Fatalf("SetAllRGB: %v", err)
	}
	if written["orion:red:ring1"] != "8" || written["orion:blue:ring0"] != "7" {
		t.Fatalf("SetAllRGB mismatch: %v", written)
	}
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if written["orion:red:ring0"] != "0" {
		t.Fatalf("Stop must blank the ring, got %q", written["orion:red:ring0"])
	}
}

func TestLedRing_LedfbTriggerGuardAndRestore(t *testing.T) {
	triggers := map[string]string{
		"orion:red:ring5":   "none [ledfb-ring] timer\n",
		"orion:green:ring5": "none [ledfb-ring] timer\n",
		"orion:blue:ring5":  "none [ledfb-ring] timer\n",
	}
	brightness := make(map[string]string)
	l := &ledRing{
		lg: log.New(io.Discard, "", 0),
		writeNode: func(node, val string) error {
			brightness[node] = val
			return nil
		},
		readTrigger: func(node string) ([]byte, error) {
			if s, ok := triggers[node]; ok {
				return []byte(s), nil
			}
			return []byte("[none]"), nil
		},
		writeTrigger: func(node, val string) error {
			triggers[node] = val
			return nil
		},
	}
	if err := l.SetPixelRGB(5, 11, 22, 33); err != nil {
		t.Fatalf("SetPixelRGB: %v", err)
	}
	if triggers["orion:red:ring5"] != "none" || brightness["orion:red:ring5"] != "11" {
		t.Fatalf("trigger not cleared or brightness wrong: trig=%q val=%q", triggers["orion:red:ring5"], brightness["orion:red:ring5"])
	}
	if err := l.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if triggers["orion:red:ring5"] != "ledfb-ring" || brightness["orion:red:ring5"] != "0" {
		t.Fatalf("trigger not restored on Stop or brightness not zeroed: trig=%q val=%q", triggers["orion:red:ring5"], brightness["orion:red:ring5"])
	}
}

func TestStation_ProfileAndWiring(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*station)
	s.led.sysfsRoot = t.TempDir()
	s.display = fbscreen.New(log.New(io.Discard, "", 0), fbscreen.Config{
		SysfsGraphicsRoot: t.TempDir(),
		DevRoots:          []string{t.TempDir()},
	})
	defer func() { _ = st.Close() }()

	if st.ID() != "station-3" || st.Platform() != "orion" {
		t.Fatalf("identity mismatch: %s / %s", st.ID(), st.Platform())
	}
	caps := st.Capabilities().Normalize()
	if !caps.Has(capability.FeatureLEDRing) || !caps.Has(capability.FeatureInputMicSw) ||
		!caps.Has(capability.FeatureInputBtns) || !caps.Has(capability.FeatureAudioRawCap) ||
		!caps.Has(capability.FeatureAudioAEC) || !caps.Has(capability.FeatureDisplayText) {
		t.Fatalf("verified features must be claimed: %v", caps.Features)
	}
	if _, ok := st.LED().(platform.AddressableLEDSubsystem); !ok {
		t.Fatal("orion LED must implement platform.AddressableLEDSubsystem")
	}
	if mc, ok := st.Audio().(hal.MultichannelAudioController); !ok {
		t.Fatal("orion audio must implement hal.MultichannelAudioController")
	} else {
		info := mc.NativeStreamInfo()
		if info.SampleRate != 96000 || info.Channels != 6 || info.Layout != hal.LayoutMics6Ch {
			t.Fatalf("unexpected orion NativeStreamInfo: %+v", info)
		}
		if !mc.AECReferenceAvailable() {
			t.Fatal("orion AEC reference stream must be configured")
		}
	}
	if a, ok := st.Audio().(interface{ MuteAvailable() bool }); !ok || !a.MuteAvailable() {
		t.Fatal("orion audio must report 3-amp hardware mute available")
	}
	if mg, ok := st.Audio().(hal.MicrophoneGainController); !ok {
		t.Fatal("orion audio must implement hal.MicrophoneGainController (Loopback PDM Gain)")
	} else if minG, maxG := mg.MicrophoneGainRange(); minG != 0 || maxG != 24 {
		t.Fatalf("unexpected orion MicGain range: [%d, %d], want [0, 24]", minG, maxG)
	}
	if err := st.LED().PlayPattern("boot"); err != hal.ErrUnsupported {
		t.Fatalf("patterns: expected ErrUnsupported, got %v", err)
	}
	if st.Display().IsAvailable() {
		t.Fatal("display availability must be false when fb sysfs is absent")
	}
	if err := st.Display().SetText("12:34"); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("display SetText without fb: expected ErrUnavailable, got %v", err)
	}
	_ = fmt.Sprint(st.Name())
}

func TestSysfsErrorsAndUnusedStop(t *testing.T) {
	sentinel := errors.New("write failed")
	calls := 0
	l := &ledRing{writeNode: func(string, string) error { calls++; return sentinel }}
	if err := l.Stop(); err != nil || calls != 0 {
		t.Fatalf("unused Stop: calls=%d err=%v", calls, err)
	}
	if err := l.SetRGB(1, 2, 3); !errors.Is(err, sentinel) {
		t.Fatalf("SetRGB hid error: %v", err)
	}
	if err := l.SetState("muted"); !errors.Is(err, sentinel) {
		t.Fatalf("SetState hid error: %v", err)
	}
	if err := l.Stop(); !errors.Is(err, sentinel) {
		t.Fatalf("Stop hid error: %v", err)
	}
}
