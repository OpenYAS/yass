package led

import (
	"context"
	"sync"
	"testing"
	"time"
)

type mockMultiTarget struct {
	mu     sync.Mutex
	rgb    [3]uint8
	pixels [][3]uint8
}

func (m *mockMultiTarget) SetRGB(r, g, b uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rgb = [3]uint8{r, g, b}
	return nil
}

func (m *mockMultiTarget) SetAllRGB(colors [][3]uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pixels = append([][3]uint8(nil), colors...)
	return nil
}

func TestAutonomousPatterns(t *testing.T) {
	// 1. Breathing
	b := NewBreathingPattern(Color{100, 50, 255}, 100*time.Millisecond, 10)
	if !b.Loop || len(b.Frames) != 10 {
		t.Fatalf("unexpected breathing pattern: %+v", b)
	}

	// 2. Pulse
	p := NewPulsePattern(Color{255, 0, 0}, 50*time.Millisecond, 50*time.Millisecond, 3)
	if p.Loop || len(p.Frames) != 6 {
		t.Fatalf("unexpected pulse pattern: %+v", p)
	}

	// 3. Rotating
	r := NewRotatingPattern(Color{0, 255, 255}, 3, 300*time.Millisecond)
	if !r.Loop || len(r.Frames) != 3 {
		t.Fatalf("unexpected rotating pattern: %+v", r)
	}
	// Check frame 0 has pixel 0 active
	if r.Frames[0].Colors[0] != [3]uint8{0, 255, 255} {
		t.Fatalf("frame 0 active pixel mismatch: %+v", r.Frames[0].Colors)
	}

	// 4. Volume
	v := NewVolumePattern(70, 3)
	if len(v.Frames) != 1 || len(v.Frames[0].Colors) != 3 {
		t.Fatalf("unexpected volume pattern: %+v", v)
	}
	// 70% of 3 is 2 active LEDs (indices 0 and 1)
	if v.Frames[0].Colors[0][1] == 0 || v.Frames[0].Colors[1][1] == 0 {
		t.Fatalf("expected 2 active green LEDs for 70%% volume: %+v", v.Frames[0].Colors)
	}
	if v.Frames[0].Colors[2] != [3]uint8{0, 0, 0} {
		t.Fatalf("expected 3rd LED off: %+v", v.Frames[0].Colors[2])
	}

	// 5. Semantic helper GeneratePattern
	for _, name := range []string{"listening", "thinking", "error", "volume", "rotating", "breathing"} {
		pat := GeneratePattern(name, 3)
		if pat == nil || len(pat.Frames) == 0 {
			t.Fatalf("failed to generate pattern %q", name)
		}
	}
	if GeneratePattern("nonexistent", 3) != nil {
		t.Fatal("unknown pattern must return nil")
	}
}

func TestAnimator_MultiTarget(t *testing.T) {
	target := &mockMultiTarget{}
	a := NewAnimator(target, [3]uint8{0, 0, 0})

	rot := NewRotatingPattern(Color{255, 0, 0}, 3, 100*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	if err := a.Play(ctx, rot); err != nil {
		t.Fatalf("Play error: %v", err)
	}

	time.Sleep(50 * time.Millisecond)
	target.mu.Lock()
	pixels := len(target.pixels)
	target.mu.Unlock()

	if pixels != 3 {
		t.Fatalf("expected MultiTarget SetAllRGB to receive 3 pixels, got %d", pixels)
	}

	if err := a.Stop(); err != nil {
		t.Fatalf("Stop error: %v", err)
	}
}
