package led

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Target is the minimal LED surface an Animator drives. HAL LED
// controllers and low-level drivers both satisfy it.
type Target interface {
	SetRGB(r, g, b uint8) error
}

// MultiTarget extends Target for controllers supporting atomic multi-LED color updates.
type MultiTarget interface {
	Target
	SetAllRGB(colors [][3]uint8) error
}

// Animator plays .led patterns on a Target with replacement semantics:
// starting a new animation cancels the previous one, and Stop restores
// the "off" color. It is safe for concurrent use.
type Animator struct {
	target Target
	off    [3]uint8

	mu      sync.Mutex // serializes replacement, stop and target writes
	stateMu sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewAnimator creates an Animator driving target. offColor is applied by
// Stop (usually black).
func NewAnimator(target Target, offColor [3]uint8) *Animator {
	return &Animator{target: target, off: offColor}
}

// PlayData parses data as a .led pattern and animates it. The animation
// lives at most until ctx is done; starting another animation on the same
// Animator replaces it. Returns after the animation goroutine is started,
// not after it finishes.
func (a *Animator) PlayData(ctx context.Context, data string) error {
	pat, err := ParsePattern(strings.NewReader(data))
	if err != nil {
		return fmt.Errorf("parse pattern: %w", err)
	}
	return a.Play(ctx, pat)
}

// Play animates pat with the same replacement semantics as PlayData.
func (a *Animator) Play(ctx context.Context, pat *Pattern) error {
	if err := validatePattern(pat); err != nil {
		return err
	}

	// Own the frame data: callers may reuse their Pattern after Play returns.
	owned := *pat
	owned.Frames = make([]Frame, len(pat.Frames))
	for i, frame := range pat.Frames {
		owned.Frames[i] = Frame{
			Colors:     append([][3]uint8(nil), frame.Colors...),
			DurationMs: frame.DurationMs,
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
	animCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	a.stateMu.Lock()
	a.cancel, a.done = cancel, done
	a.stateMu.Unlock()

	go func() {
		defer func() {
			cancel()
			a.stateMu.Lock()
			a.cancel = nil
			a.stateMu.Unlock()
			close(done)
		}()
		multi, hasMulti := a.target.(MultiTarget)
		_ = PlayPatternLoop(animCtx, &owned, func(colors [][3]uint8) {
			if hasMulti && len(colors) > 1 {
				if err := multi.SetAllRGB(colors); err != nil {
					cancel()
				}
				return
			}
			c := colors[0]
			if err := a.target.SetRGB(c[0], c[1], c[2]); err != nil {
				cancel()
			}
		})
	}()
	return nil
}

// PlayFilePattern starts a named pattern by delegating to the target's
// firmware player, cancelling any data-driven animation first.
func (a *Animator) PlayNamed(name string, play func(name string) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
	return play(name)
}

// stopLocked joins the worker before a replacement can write to the target.
// The worker only uses stateMu, so waiting while holding mu cannot deadlock it.
func (a *Animator) stopLocked() {
	a.stateMu.Lock()
	cancel, done := a.cancel, a.done
	a.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Stop joins any active animation and applies the off color. No old frame
// can be written after Stop returns. Target writes must eventually return.
func (a *Animator) Stop() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopLocked()
	return a.target.SetRGB(a.off[0], a.off[1], a.off[2])
}

// Active reports whether a data-driven animation is currently running.
func (a *Animator) Active() bool {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.cancel != nil
}

func validatePattern(pat *Pattern) error {
	if pat == nil || len(pat.Frames) == 0 {
		return errors.New("nil or empty pattern")
	}
	for i, frame := range pat.Frames {
		if len(frame.Colors) == 0 || frame.DurationMs <= 0 {
			return fmt.Errorf("frame %d: colors and positive duration are required", i)
		}
	}
	return nil
}

// PlayPatternLoop renders pat frame by frame by calling onFrame for every
// frame, honouring Loop and returning when ctx is done. It returns
// context.Canceled on cancellation.
func PlayPatternLoop(ctx context.Context, pat *Pattern, onFrame func(colors [][3]uint8)) error {
	if err := validatePattern(pat); err != nil {
		return err
	}

	timer := time.NewTimer(0)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		for fIdx := 0; fIdx < len(pat.Frames); fIdx++ {
			if err := ctx.Err(); err != nil {
				return err
			}

			curFrame := pat.Frames[fIdx]
			onFrame(curFrame.Colors)

			timer.Reset(curFrame.DurationMs)
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return ctx.Err()
			case <-timer.C:
			}
		}

		if !pat.Loop {
			break
		}
	}

	return nil
}
