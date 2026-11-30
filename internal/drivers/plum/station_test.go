package plum

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"testing"

	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func testOptions() platform.Options {
	return platform.Options{Logger: log.New(io.Discard, "", 0)}
}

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

	// 1-based indices on plum (ring1..ring3).
	if err := l.SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}
	for ring := 1; ring <= 3; ring++ {
		r := written[fmt.Sprintf("plum:red:ring%d", ring)]
		g := written[fmt.Sprintf("plum:green:ring%d", ring)]
		b := written[fmt.Sprintf("plum:blue:ring%d", ring)]
		if r != "100" || g != "50" || b != "255" {
			t.Fatalf("ring%d mismatch: R=%s G=%s B=%s", ring, r, g, b)
		}
	}
	if _, ok := written["plum:red:ring0"]; ok {
		t.Fatal("ring0 must not exist (1-based)")
	}
	if _, ok := written["plum:red:ring4"]; ok {
		t.Fatal("ring4 must not exist (3 segments)")
	}

	if err := l.SetState("muted"); err != nil {
		t.Fatalf("SetState error: %v", err)
	}
	if written["plum:red:ring1"] != "255" {
		t.Fatalf("muted color mismatch: %q", written["plum:red:ring1"])
	}

	var addr platform.AddressableLEDSubsystem = l
	if addr.LEDCount() != 3 {
		t.Fatalf("expected 3 addressable segments on plum, got %d", addr.LEDCount())
	}
	if err := addr.SetPixelRGB(2, 10, 20, 30); err != nil {
		t.Fatalf("SetPixelRGB(2): %v", err)
	}
	if written["plum:red:ring3"] != "10" || written["plum:green:ring3"] != "20" || written["plum:blue:ring3"] != "30" {
		t.Fatalf("expected 0-based index 2 -> 1-based ring3, got %+v", written)
	}
	if err := addr.SetPixelRGB(3, 1, 2, 3); err == nil {
		t.Fatal("index >= 3 must fail")
	}
	if err := addr.SetAllRGB([][3]uint8{{1, 2, 3}, {4, 5, 6}}); err != nil {
		t.Fatalf("SetAllRGB(2): %v", err)
	}
	if written["plum:green:ring2"] != "5" {
		t.Fatalf("SetAllRGB ring2 mismatch: %+v", written)
	}
	if err := addr.SetAllRGB(make([][3]uint8, 4)); err == nil {
		t.Fatal(">3 colors must fail")
	}
}

func TestStation_ProfileAndWiring(t *testing.T) {
	st, err := New(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	defer func() { _ = st.Close() }()

	if st.ID() != "station-lite-2" || st.Platform() != "plum" {
		t.Fatalf("identity mismatch: %s / %s", st.ID(), st.Platform())
	}
	caps := st.Capabilities().Normalize()
	if !caps.Has(capability.FeatureInputMicSw) || !caps.Has(capability.FeatureAudioRawCap) {
		t.Fatalf("verified features must be claimed: %v", caps.Features)
	}
	if mc, ok := st.Audio().(hal.MultichannelAudioController); !ok {
		t.Fatal("plum audio must implement hal.MultichannelAudioController")
	} else {
		info := mc.NativeStreamInfo()
		if info.SampleRate != 48000 || info.Channels != 8 || info.Layout != hal.LayoutRaw8Ch {
			t.Fatalf("unexpected plum NativeStreamInfo: %+v", info)
		}
		if mc.AECReferenceAvailable() {
			t.Fatal("plum TDM loopback/AEC map is unverified; AEC must not be claimed")
		}
	}
	if !caps.Has(capability.FeatureInputBtns) {
		t.Fatal("touch keycodes verified in plum-fdt.dts")
	}
	if !caps.Has(capability.FeatureDisplayText) {
		t.Fatal("clock segment mapping verified in plum-fdt.dts and 0001-plum.patch")
	}
	written := map[string]string{}
	st.(*station).display.WriteNode = func(node, val string) error {
		written[node] = val
		return nil
	}
	if err := st.Display().SetText("12:34"); err != nil {
		t.Fatalf("plum SetText failed: %v", err)
	}
	if written["plum:white:clockDH"] != "255" || written["plum:white:clockDL"] != "255" || written["plum:white:clockB0"] != "255" {
		t.Fatalf("unexpected plum clock segments: %+v", written)
	}
	st.(*station).input = evdev.NewMultiInput(4)
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestInput_MutePath(t *testing.T) {
	st, err := New(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	defer func() { _ = st.Close() }()

	s := st.(*station)
	if st.Input().IsMicMuted() {
		t.Fatal("expected unmuted by default")
	}
	s.input.SetMuteState(true, true)
	if !st.Input().IsMicMuted() {
		t.Fatal("expected muted")
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-st.Input().Events(); ok {
		t.Fatal("event stream must be closed after Close")
	}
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
