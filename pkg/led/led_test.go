package led

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParsePattern_DirectivesAndFrames(t *testing.T) {
	raw := `
# comment
loop
smooth 50
no_size_optimization
6B0FFF 00FF00 123456 20
FF0000 0000FF FFFFFF 40
`
	pat, err := ParsePattern(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParsePattern error: %v", err)
	}

	if !pat.Loop {
		t.Errorf("expected Loop=true")
	}
	if pat.Smooth != 50 {
		t.Errorf("expected Smooth=50, got %d", pat.Smooth)
	}
	if !pat.NoSizeOptimization {
		t.Errorf("expected NoSizeOptimization=true")
	}
	if len(pat.Frames) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(pat.Frames))
	}

	f1 := pat.Frames[0]
	if f1.DurationMs != 20*time.Millisecond {
		t.Errorf("f1 duration mismatch: %v", f1.DurationMs)
	}
	if len(f1.Colors) != 3 {
		t.Fatalf("f1 expected 3 colors, got %d", len(f1.Colors))
	}
	if f1.Colors[0] != [3]uint8{0x6B, 0x0F, 0xFF} {
		t.Errorf("f1 color 0 mismatch: %v", f1.Colors[0])
	}

	f2 := pat.Frames[1]
	if f2.DurationMs != 40*time.Millisecond {
		t.Errorf("f2 duration mismatch: %v", f2.DurationMs)
	}
	if f2.Colors[0] != [3]uint8{0xFF, 0x00, 0x00} {
		t.Errorf("f2 color 0 mismatch: %v", f2.Colors[0])
	}
}

func TestParsePattern_ZeroDurationDefaultsTo20ms(t *testing.T) {
	pat, err := ParsePattern(strings.NewReader("FF0000 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if pat.Frames[0].DurationMs != 20*time.Millisecond {
		t.Fatalf("expected default 20ms, got %v", pat.Frames[0].DurationMs)
	}
}

func TestParsePattern_Errors(t *testing.T) {
	cases := map[string]string{
		"empty":               "",
		"bad duration":        "FF0000 abc\n",
		"negative dur":        "FF0000 -5\n",
		"bad hex len":         "FF00 10\n",
		"bad hex chars":       "GGGGGG 10\n",
		"only directive":      "loop\n",
		"duration overflow":   "FF0000 9223372036854775807\n",
		"duration wraparound": "FF0000 18446744073710\n",
	}
	for name, raw := range cases {
		if _, err := ParsePattern(strings.NewReader(raw)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestParsePatternWithLimits(t *testing.T) {
	lim := Limits{MaxFrames: 2, MaxColors: 2, MaxBytes: 64}

	if _, err := ParsePatternWithLimits(strings.NewReader("FF0000 10\n00FF00 10\n0000FF 10\n"), lim); err == nil {
		t.Error("expected too-many-frames error")
	}
	if _, err := ParsePatternWithLimits(strings.NewReader("FF0000 00FF00 0000FF 10\n"), lim); err == nil {
		t.Error("expected too-many-colors error")
	}
	big := strings.Repeat("FF0000 10\n", 100)
	if _, err := ParsePatternWithLimits(strings.NewReader(big), lim); err == nil {
		t.Error("expected byte-limit error")
	}
	if _, err := ParsePatternWithLimits(strings.NewReader("FF0000 10\n"), lim); err != nil {
		t.Errorf("small pattern must parse: %v", err)
	}
}

func TestInterpolateRGB(t *testing.T) {
	c1 := [3]uint8{0, 100, 200}
	c2 := [3]uint8{100, 200, 100}

	mid := InterpolateRGB(c1, c2, 0.5)
	if mid[0] != 50 || mid[1] != 150 || mid[2] != 150 {
		t.Errorf("unexpected interpolated color: %v", mid)
	}

	if InterpolateRGB(c1, c2, 0.0) != c1 {
		t.Errorf("t=0.0 must return c1")
	}
	if InterpolateRGB(c1, c2, 1.0) != c2 {
		t.Errorf("t=1.0 must return c2")
	}
}

func TestPlayPatternLoop_Cancellation(t *testing.T) {
	raw := `
loop
FF0000 10
00FF00 10
`
	pat, err := ParsePattern(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var frameCount int
	var mu sync.Mutex

	done := make(chan error, 1)
	go func() {
		done <- PlayPatternLoop(ctx, pat, func(colors [][3]uint8) {
			mu.Lock()
			frameCount++
			mu.Unlock()
		})
	}()

	time.Sleep(35 * time.Millisecond)
	cancel()

	err = <-done
	if err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	mu.Lock()
	count := frameCount
	mu.Unlock()
	if count < 2 {
		t.Errorf("expected at least 2 frames played, got %d", count)
	}
}

// recordingTarget collects SetRGB calls for assertions.
type recordingTarget struct {
	mu     sync.Mutex
	colors [][3]uint8
}

func (r *recordingTarget) SetRGB(red, g, b uint8) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.colors = append(r.colors, [3]uint8{red, g, b})
	return nil
}

func (r *recordingTarget) last() [3]uint8 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.colors) == 0 {
		return [3]uint8{}
	}
	return r.colors[len(r.colors)-1]
}

func TestAnimator_ReplacementAndStop(t *testing.T) {
	target := &recordingTarget{}
	a := NewAnimator(target, [3]uint8{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.PlayData(ctx, "loop\nFF0000 10\n"); err != nil {
		t.Fatal(err)
	}
	if !a.Active() {
		t.Fatal("expected active animation")
	}

	// Starting a second animation must replace the first.
	if err := a.PlayData(context.Background(), "00FF00 10\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)

	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	if a.Active() {
		t.Fatal("expected animation stopped")
	}
	if last := target.last(); last != ([3]uint8{0, 0, 0}) {
		t.Fatalf("expected off color after Stop, got %v", last)
	}
}

func TestAnimator_RejectsGarbage(t *testing.T) {
	a := NewAnimator(&recordingTarget{}, [3]uint8{})
	if err := a.PlayData(context.Background(), "not a pattern"); err == nil {
		t.Fatal("expected parse error")
	}
	if a.Active() {
		t.Fatal("no animation should have started")
	}
}

func TestStateColorAndParse(t *testing.T) {
	c, ok := StateColor(StateListening)
	if !ok || c != (Color{100, 50, 255}) {
		t.Fatalf("listening color mismatch: %v %v", c, ok)
	}
	if _, ok := StateColor("bogus"); ok {
		t.Fatal("unknown state must not resolve")
	}
	if ParseState("LISTENING") != StateListening {
		t.Fatal("ParseState must be case-insensitive")
	}
	if ParseState("who knows") != StateOff {
		t.Fatal("unknown state maps to off")
	}

	target := &recordingTarget{}
	if err := SetState(target, StateMuted); err != nil {
		t.Fatal(err)
	}
	if target.last() != ([3]uint8{255, 0, 0}) {
		t.Fatalf("muted color mismatch: %v", target.last())
	}
}
