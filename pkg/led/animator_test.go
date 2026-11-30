package led

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type gatedTarget struct {
	recordingTarget
	entered chan struct{}
	release chan struct{}
	writes  chan [3]uint8
	once    sync.Once
}

func (g *gatedTarget) SetRGB(r, green, b uint8) error {
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	_ = g.recordingTarget.SetRGB(r, green, b)
	g.writes <- [3]uint8{r, green, b}
	return nil
}

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker")
	}
}

func TestAnimator_ReplacementJoinsBlockedWrite(t *testing.T) {
	for _, operation := range []string{"stop", "data", "named"} {
		t.Run(operation, func(t *testing.T) {
			target := &gatedTarget{
				entered: make(chan struct{}), release: make(chan struct{}),
				writes: make(chan [3]uint8, 16),
			}
			a := NewAnimator(target, [3]uint8{})
			var release sync.Once
			unblock := func() { release.Do(func() { close(target.release) }) }
			t.Cleanup(func() { unblock(); _ = a.Stop() })
			if err := a.PlayData(context.Background(), "loop\nFF0000 10000\n"); err != nil {
				t.Fatal(err)
			}
			waitSignal(t, target.entered)

			done := make(chan error, 1)
			go func() {
				switch operation {
				case "stop":
					done <- a.Stop()
				case "data":
					done <- a.PlayData(context.Background(), "00FF00 10000\n")
				case "named":
					done <- a.PlayNamed("green", func(string) error { return target.SetRGB(0, 255, 0) })
				}
			}()
			select {
			case err := <-done:
				t.Fatalf("replacement returned before the old write completed: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			unblock()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("replacement did not finish after old write completed")
			}
			want := [3]uint8{0, 255, 0}
			if operation == "stop" {
				want = [3]uint8{}
			}
			for _, expected := range [][3]uint8{{255, 0, 0}, want} {
				select {
				case got := <-target.writes:
					if got != expected {
						t.Fatalf("write order: got %v, want %v", got, expected)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("expected target write")
				}
			}
			if got := target.last(); got != want {
				t.Fatalf("late frame overwrote replacement: got %v, want %v", got, want)
			}
		})
	}
}

func TestAnimator_OwnsPatternFrames(t *testing.T) {
	target := &gatedTarget{
		entered: make(chan struct{}), release: make(chan struct{}),
		writes: make(chan [3]uint8, 16),
	}
	a := NewAnimator(target, [3]uint8{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(target.release) }) }
	t.Cleanup(func() { unblock(); _ = a.Stop() })
	pat := &Pattern{Frames: []Frame{
		{Colors: [][3]uint8{{255, 0, 0}}, DurationMs: time.Millisecond},
		{Colors: [][3]uint8{{0, 255, 0}}, DurationMs: time.Millisecond},
	}}
	if err := a.Play(context.Background(), pat); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, target.entered)
	pat.Frames[1].Colors[0] = [3]uint8{0, 0, 255}
	pat.Frames[1].DurationMs = 0
	unblock()
	for _, want := range [][3]uint8{{255, 0, 0}, {0, 255, 0}} {
		select {
		case got := <-target.writes:
			if got != want {
				t.Fatalf("mutated caller data affected playback: got %v, want %v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("missing frame")
		}
	}
}

func TestAnimator_RejectsInvalidFramesAndCanceledContext(t *testing.T) {
	a := NewAnimator(&recordingTarget{}, [3]uint8{})
	for _, frame := range []Frame{
		{DurationMs: time.Millisecond},
		{Colors: [][3]uint8{{1, 2, 3}}},
		{Colors: [][3]uint8{{1, 2, 3}}, DurationMs: -time.Millisecond},
	} {
		pat := &Pattern{Frames: []Frame{frame}}
		if err := a.Play(context.Background(), pat); err == nil {
			t.Fatalf("accepted invalid frame: %+v", frame)
		}
		if err := PlayPatternLoop(context.Background(), pat, func([][3]uint8) {
			t.Fatal("invalid frame was rendered")
		}); err == nil {
			t.Fatalf("loop accepted invalid frame: %+v", frame)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.PlayData(ctx, "FFFFFF 20\n"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled play: %v", err)
	}
	if a.Active() {
		t.Fatal("invalid or canceled play started a worker")
	}
}

func TestAnimator_ConcurrentReplaceAndStop(t *testing.T) {
	target := &recordingTarget{}
	a := NewAnimator(target, [3]uint8{})
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if err := a.PlayData(context.Background(), "loop\nAABBCC 1\n"); err != nil {
					t.Error(err)
					return
				}
				_ = a.Active()
				if err := a.Stop(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	waitSignal(t, done)
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	if a.Active() || target.last() != ([3]uint8{}) {
		t.Fatal("concurrent replacement left an active worker or a late frame")
	}
}

type failingTarget struct{ calls chan struct{} }

func (f failingTarget) SetRGB(uint8, uint8, uint8) error {
	f.calls <- struct{}{}
	return errors.New("write failed")
}

func TestAnimator_TargetErrorStopsLoop(t *testing.T) {
	target := failingTarget{calls: make(chan struct{}, 8)}
	a := NewAnimator(target, [3]uint8{})
	if err := a.PlayData(context.Background(), "loop\nFFFFFF 1\n"); err != nil {
		t.Fatal(err)
	}
	waitSignal(t, target.calls)
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for a.Active() {
		select {
		case <-target.calls:
			t.Fatal("failed target was written again")
		case <-deadline.C:
			t.Fatal("worker remained active after target error")
		case <-time.After(time.Millisecond):
		}
	}
}
