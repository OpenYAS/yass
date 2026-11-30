package lite

import (
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
)

func newTestOptions() platform.Options {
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

	// Set purple RGB(100, 50, 255).
	if err := l.SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}

	for ring := 1; ring <= 3; ring++ {
		r := written[fmt.Sprintf("micro:red:ring%d", ring)]
		g := written[fmt.Sprintf("micro:green:ring%d", ring)]
		b := written[fmt.Sprintf("micro:blue:ring%d", ring)]
		if r != "100" || g != "50" || b != "255" {
			t.Fatalf("ring%d mismatch: R=%s G=%s B=%s", ring, r, g, b)
		}
	}

	// Named states map to colors.
	for k := range written {
		delete(written, k)
	}
	if err := l.SetState("muted"); err != nil {
		t.Fatalf("SetState error: %v", err)
	}
	if written["micro:red:ring1"] != "255" || written["micro:green:ring1"] != "0" {
		t.Fatalf("muted state mismatch: %v", written)
	}
}

func TestLedRing_NoSysfsFallsBackToPatterns(t *testing.T) {
	// Without sysfs nodes and without the firmware player, the driver
	// must report honest errors instead of silently succeeding.
	l := &ledRing{lg: log.New(io.Discard, "", 0), sysfsRoot: t.TempDir()}
	if l.hasSysfs() {
		t.Fatal("expected hasSysfs to be false")
	}
	if l.RGBAvailable() {
		t.Fatal("RGBAvailable must be false without sysfs or led_util")
	}
	if err := l.SetRGB(1, 2, 3); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("arbitrary color must be ErrUnsupported, got %v", err)
	}
	if err := l.SetRGB(100, 50, 255); err == nil {
		t.Fatal("state color fallback must fail without led_util present")
	}
	if err := l.SetState("listening"); err == nil {
		t.Fatal("pattern fallback must fail without ledpatterns present")
	}
}

func TestTouchInput_MuteState(t *testing.T) {
	st, err := New(newTestOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	st.(*station).led.ledUtilPath = t.TempDir() + "/missing-player"
	st.(*station).led.patternDir = t.TempDir()
	defer func() { _ = st.Close() }()

	if st.Input().IsMicMuted() {
		t.Fatal("expected unmuted by default")
	}
	s := st.(*station)
	s.input.setMuted(true)
	if !st.Input().IsMicMuted() {
		t.Fatal("expected muted after switch event")
	}
	// Closing the station closes the event stream exactly once.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-st.Input().Events(); ok {
		t.Fatal("event stream must be closed after Close")
	}
}

func TestPatternNameValidation(t *testing.T) {
	if !utf8.ValidString("alice_listening") {
		t.Fatal("sanity")
	}
	if !validPatternOK(t, "alice_listening") || !validPatternOK(t, "volume-2") {
		t.Fatal("valid names rejected")
	}
	if validPatternOK(t, "../evil") || validPatternOK(t, "with space") || validPatternOK(t, "") {
		t.Fatal("invalid names accepted")
	}
}

func validPatternOK(t *testing.T, name string) bool {
	st, err := New(newTestOptions())
	if err != nil {
		return false
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	st.(*station).led.ledUtilPath = t.TempDir() + "/missing-player"
	st.(*station).led.patternDir = t.TempDir()
	defer func() { _ = st.Close() }()
	// PlayPattern on a name whose file does not exist fails with an os
	// error, not the "invalid LED pattern" error.
	err = st.LED().PlayPattern(name)
	if err == nil {
		return false
	}
	return err.Error() != "invalid LED pattern"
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

func TestLedRing_AddressableLED(t *testing.T) {
	written := make(map[string]string)
	l := &ledRing{
		writeNode: func(node, val string) error {
			written[node] = val
			return nil
		},
	}

	if l.LEDCount() != 3 {
		t.Fatalf("expected 3 LEDs, got %d", l.LEDCount())
	}

	// Range checking
	if err := l.SetPixelRGB(-1, 255, 0, 0); err == nil {
		t.Fatal("negative index accepted")
	}
	if err := l.SetPixelRGB(3, 255, 0, 0); err == nil {
		t.Fatal("out of bounds index accepted")
	}

	// Set pixel 0 (ring 1) to red
	if err := l.SetPixelRGB(0, 255, 10, 20); err != nil {
		t.Fatalf("SetPixelRGB error: %v", err)
	}
	if written["micro:red:ring1"] != "255" || written["micro:green:ring1"] != "10" || written["micro:blue:ring1"] != "20" {
		t.Fatalf("ring1 mismatch: %v", written)
	}

	// Set pixel 2 (ring 3) to blue
	if err := l.SetPixelRGB(2, 0, 0, 255); err != nil {
		t.Fatalf("SetPixelRGB error: %v", err)
	}
	if written["micro:red:ring3"] != "0" || written["micro:green:ring3"] != "0" || written["micro:blue:ring3"] != "255" {
		t.Fatalf("ring3 mismatch: %v", written)
	}

	// SetAllRGB with 3 colors: green, yellow, cyan
	allColors := [][3]uint8{
		{0, 255, 0},
		{255, 255, 0},
		{0, 255, 255},
	}
	if err := l.SetAllRGB(allColors); err != nil {
		t.Fatalf("SetAllRGB error: %v", err)
	}
	if written["micro:green:ring1"] != "255" || written["micro:red:ring2"] != "255" || written["micro:blue:ring3"] != "255" {
		t.Fatalf("SetAllRGB mismatch: %v", written)
	}

	// Invalid slice lengths must return error
	if err := l.SetAllRGB([][3]uint8{{0, 255, 0}}); err == nil {
		t.Fatal("expected error for too short colors slice")
	}
	if err := l.SetAllRGB([][3]uint8{{0, 255, 0}, {255, 0, 0}, {0, 0, 255}, {10, 20, 30}}); err == nil {
		t.Fatal("expected error for too long colors slice")
	}
}

func TestLedRing_SequentialPatternPlayback(t *testing.T) {
	var mu sync.Mutex
	type frameWrite struct {
		time  time.Time
		nodes map[string]string
	}
	var writes []frameWrite
	currentFrame := make(map[string]string)

	l := &ledRing{
		lg: log.New(io.Discard, "", 0),
		writeNode: func(node, val string) error {
			mu.Lock()
			currentFrame[node] = val
			if len(currentFrame) == 9 {
				snapshot := make(map[string]string, 9)
				for k, v := range currentFrame {
					snapshot[k] = v
				}
				writes = append(writes, frameWrite{time: time.Now(), nodes: snapshot})
				currentFrame = make(map[string]string)
			}
			mu.Unlock()
			return nil
		},
	}

	// Play rotating pattern (period 600ms / 3 LEDs = 200ms per frame)
	if err := l.PlayPattern("rotating"); err != nil {
		t.Fatalf("PlayPattern error: %v", err)
	}

	// Wait enough time to observe multiple sequential frames (e.g. 500ms for ~2-3 frames)
	time.Sleep(500 * time.Millisecond)

	mu.Lock()
	frameCount := len(writes)
	mu.Unlock()

	if frameCount < 2 {
		t.Fatalf("expected at least 2 frames delivered over time, got %d", frameCount)
	}

	// Verify that frames are distinct (animation is moving, not static)
	mu.Lock()
	first := writes[0].nodes
	second := writes[1].nodes
	mu.Unlock()

	if first["micro:red:ring1"] == second["micro:red:ring1"] &&
		first["micro:red:ring2"] == second["micro:red:ring2"] {
		t.Fatalf("frames 0 and 1 are identical (pattern is static): frame0=%v, frame1=%v", first, second)
	}

	// Stop must turn off all rings and halt further frames
	if err := l.Stop(); err != nil {
		t.Fatalf("Stop error: %v", err)
	}

	mu.Lock()
	countAfterStop := len(writes)
	mu.Unlock()

	time.Sleep(300 * time.Millisecond)

	mu.Lock()
	countLater := len(writes)
	mu.Unlock()

	if countLater > countAfterStop {
		t.Fatalf("frames were delivered after Stop: before=%d, after=%d", countAfterStop, countLater)
	}
}

func TestLedRing_PatternCancellationByDirectWrite(t *testing.T) {
	var mu sync.Mutex
	lastValues := make(map[string]string)

	l := &ledRing{
		lg: log.New(io.Discard, "", 0),
		writeNode: func(node, val string) error {
			mu.Lock()
			lastValues[node] = val
			mu.Unlock()
			return nil
		},
	}

	if err := l.PlayPattern("rotating"); err != nil {
		t.Fatalf("PlayPattern error: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	// Direct write must cancel animation immediately and apply static color
	if err := l.SetRGB(100, 200, 50); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}

	mu.Lock()
	r1, g1, b1 := lastValues["micro:red:ring1"], lastValues["micro:green:ring1"], lastValues["micro:blue:ring1"]
	mu.Unlock()

	if r1 != "100" || g1 != "200" || b1 != "50" {
		t.Fatalf("SetRGB mismatch after pattern cancellation: R=%s G=%s B=%s", r1, g1, b1)
	}

	// Let time pass and verify the rotating animation does NOT overwrite the static color
	time.Sleep(300 * time.Millisecond)

	mu.Lock()
	r2, g2, b2 := lastValues["micro:red:ring1"], lastValues["micro:green:ring1"], lastValues["micro:blue:ring1"]
	mu.Unlock()

	if r2 != "100" || g2 != "200" || b2 != "50" {
		t.Fatalf("animation overwrote direct write: R=%s G=%s B=%s", r2, g2, b2)
	}
}

func TestLedRing_ConcurrentPlayAndStop(t *testing.T) {
	l := &ledRing{
		lg: log.New(io.Discard, "", 0),
		writeNode: func(node, val string) error {
			return nil
		},
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			patterns := []string{"rotating", "alice_listening", "breathing", "volume", "off"}
			for j := 0; j < 10; j++ {
				pat := patterns[(id+j)%len(patterns)]
				_ = l.PlayPattern(pat)
				_ = l.SetRGB(uint8(id*10), uint8(j*10), 50)
				_ = l.Stop()
			}
		}(i)
	}
	wg.Wait()
	_ = l.Stop()
}
