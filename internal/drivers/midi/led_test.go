package midi

import (
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
)

func testOptions() platform.Options {
	return platform.Options{Logger: log.New(io.Discard, "", 0)}
}

// recorder records node writes split by kind (brightness vs trigger).
type recorder struct {
	writes     map[string]string
	brightness []string
	triggers   []string
}

func newRecorder() *recorder { return &recorder{writes: map[string]string{}} }

func (r *recorder) hook(node, val string) error {
	r.writes[node] = val
	if strings.HasSuffix(node, "/trigger") {
		r.triggers = append(r.triggers, node+"="+val)
	} else {
		r.brightness = append(r.brightness, node+"="+val)
	}
	return nil
}

func TestLedRing_ZeroBasedIndices(t *testing.T) {
	r := newRecorder()
	l := &ledRing{writeNode: r.hook}

	if err := l.SetRGB(12, 34, 56); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}

	// 0-based: first ring node is ring0, last is ring23; logo0..5.
	if got := r.writes["cucumber:red:ring0/brightness"]; got != "12" {
		t.Fatalf("ring0 red mismatch: %q", got)
	}
	if got := r.writes["cucumber:blue:ring23/brightness"]; got != "56" {
		t.Fatalf("ring23 blue mismatch: %q", got)
	}
	if got := r.writes["cucumber:red:logo0/brightness"]; got != "12" {
		t.Fatalf("logo0 red mismatch: %q", got)
	}
	if got := r.writes["cucumber:blue:logo5/brightness"]; got != "56" {
		t.Fatalf("logo5 blue mismatch: %q", got)
	}
	if _, ok := r.writes["cucumber:red:ring24/brightness"]; ok {
		t.Fatal("ring24 must not exist (0-based, 24 diodes)")
	}
	if _, ok := r.writes["cucumber:red:logo6/brightness"]; ok {
		t.Fatal("logo6 must not exist (0-based, 6 diodes)")
	}

	brightnessCount, triggerCount := 0, 0
	for node := range r.writes {
		if strings.HasSuffix(node, "/trigger") {
			triggerCount++
		} else {
			brightnessCount++
		}
	}
	if brightnessCount != (24+6)*3 {
		t.Fatalf("expected %d brightness nodes, got %d", (24+6)*3, brightnessCount)
	}
	// A plain SetRGB must capture first (detach stock triggers).
	if triggerCount != (24+6)*3 {
		t.Fatalf("expected %d trigger captures, got %d", (24+6)*3, triggerCount)
	}
	for _, tr := range r.triggers {
		if !strings.HasSuffix(tr, "=none") {
			t.Fatalf("capture must write none, got %q", tr)
		}
	}
}

func TestLedRing_CaptureOnceReleaseOnStop(t *testing.T) {
	r := newRecorder()
	l := &ledRing{writeNode: r.hook}

	if err := l.SetRGB(1, 2, 3); err != nil {
		t.Fatal(err)
	}
	if err := l.SetRGB(4, 5, 6); err != nil {
		t.Fatal(err)
	}
	// Second write must NOT re-capture triggers.
	noneCount := 0
	for _, tr := range r.triggers {
		if strings.HasSuffix(tr, "=none") {
			noneCount++
		}
	}
	if noneCount != (24+6)*3 {
		t.Fatalf("capture must happen once per session: got %d none-writes", noneCount)
	}

	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	// Release restores stock triggers and blanks the LEDs.
	restoreRing := r.writes["cucumber:red:ring0/trigger"]
	if restoreRing != "ledfb-ring" {
		t.Fatalf("ring trigger restore mismatch: %q", restoreRing)
	}
	restoreLogo := r.writes["cucumber:red:logo0/trigger"]
	if restoreLogo != "ledfb-logo" {
		t.Fatalf("logo trigger restore mismatch: %q", restoreLogo)
	}
	if got := r.writes["cucumber:red:ring0/brightness"]; got != "0" {
		t.Fatalf("LEDs must be blanked before release, got %q", got)
	}

	// After release, a new write captures again.
	before := len(r.triggers)
	if err := l.SetRGB(9, 9, 9); err != nil {
		t.Fatal(err)
	}
	if len(r.triggers) == before {
		t.Fatal("expected re-capture after release")
	}
}

func TestLedRing_StopWithoutCaptureDoesNotWrite(t *testing.T) {
	r := newRecorder()
	l := &ledRing{writeNode: r.hook}
	if err := l.Stop(); err != nil {
		t.Fatal(err)
	}
	if len(r.writes) != 0 {
		t.Fatal("unused Stop must not touch firmware-owned LEDs")
	}
}

func TestLedRing_AddressableLED(t *testing.T) {
	r := newRecorder()
	l := &ledRing{writeNode: r.hook}
	var addr platform.AddressableLEDSubsystem = l

	if addr.LEDCount() != 24 {
		t.Fatalf("expected 24 addressable LEDs on Midi, got %d", addr.LEDCount())
	}
	if err := addr.SetPixelRGB(-1, 1, 2, 3); err == nil {
		t.Fatal("negative pixel index must fail")
	}
	if err := addr.SetPixelRGB(24, 1, 2, 3); err == nil {
		t.Fatal("pixel index >= LEDCount must fail")
	}
	if err := addr.SetPixelRGB(5, 11, 22, 33); err != nil {
		t.Fatalf("SetPixelRGB: %v", err)
	}
	if r.writes["cucumber:red:ring5/brightness"] != "11" ||
		r.writes["cucumber:green:ring5/brightness"] != "22" ||
		r.writes["cucumber:blue:ring5/brightness"] != "33" {
		t.Fatalf("ring5 mismatch: %+v", r.writes)
	}
	if err := addr.SetAllRGB([][3]uint8{{1, 2, 3}, {4, 5, 6}}); err != nil {
		t.Fatalf("SetAllRGB partial prefix: %v", err)
	}
	if r.writes["cucumber:green:ring1/brightness"] != "5" {
		t.Fatalf("ring1 mismatch after SetAllRGB: %+v", r.writes)
	}
	if err := addr.SetAllRGB(make([][3]uint8, 25)); err == nil {
		t.Fatal("SetAllRGB with >24 colors must fail")
	}
}

func TestStation_Identity(t *testing.T) {
	st, err := New(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	defer func() { _ = st.Close() }()

	if st.ID() != "station-midi" || st.Platform() != "cucumber" {
		t.Fatalf("identity mismatch: %s / %s", st.ID(), st.Platform())
	}
	caps := st.Capabilities().Normalize()
	for _, want := range []string{"input.buttons", "input.mic_switch", "display.text", "audio.aec_reference"} {
		if !caps.Has(want) {
			t.Fatalf("midi missing expected capability %q: %v", want, caps.Features)
		}
	}
	_ = fmt.Sprint(st.Name())
}

var _ = hal.ErrUnsupported

func TestLedCaptureFailureRollsBackAndDoesNotDraw(t *testing.T) {
	sentinel := errors.New("capture failed")
	r := newRecorder()
	detaches := 0
	draws := 0
	l := &ledRing{writeNode: func(node, val string) error {
		if val == "none" {
			detaches++
			if detaches == 3 {
				return sentinel
			}
		}
		if strings.HasSuffix(node, "/brightness") {
			draws++
		}
		return r.hook(node, val)
	}}
	if err := l.SetRGB(1, 2, 3); !errors.Is(err, sentinel) {
		t.Fatalf("capture failure hidden: %v", err)
	}
	if l.captured || len(l.acquired) != 0 || draws != 0 {
		t.Fatalf("claimed capture or drew after failure: %v %v %d", l.captured, l.acquired, draws)
	}
	if r.writes["cucumber:red:ring0/trigger"] != ringTrigger || r.writes["cucumber:green:ring0/trigger"] != ringTrigger {
		t.Fatal("successful detaches were not restored")
	}
}
func TestLedReleaseRetriesFailedRestores(t *testing.T) {
	sentinel := errors.New("release failed")
	fail := false
	r := newRecorder()
	l := &ledRing{writeNode: func(node, val string) error {
		if fail && node == "cucumber:red:ring0/trigger" && val == ringTrigger {
			return sentinel
		}
		return r.hook(node, val)
	}}
	if err := l.SetRGB(1, 2, 3); err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := l.Stop(); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if l.captured || len(l.acquired) != 1 {
		t.Fatalf("release ownership: %v %v", l.captured, l.acquired)
	}
	fail = false
	if err := l.Stop(); err != nil || len(l.acquired) != 0 {
		t.Fatalf("retry: %v %v", err, l.acquired)
	}
}
func TestLedBrightnessFailurePropagatesAndReleaseContinues(t *testing.T) {
	sentinel := errors.New("brightness failed")
	r := newRecorder()
	l := &ledRing{writeNode: func(node, val string) error {
		if strings.HasSuffix(node, "/brightness") {
			return sentinel
		}
		return r.hook(node, val)
	}}
	if err := l.SetRGB(1, 2, 3); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if err := l.Stop(); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if l.captured || len(l.acquired) != 0 {
		t.Fatal("brightness error prevented trigger release")
	}
}
