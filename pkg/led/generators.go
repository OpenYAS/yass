package led

import (
	"math"
	"strings"
	"time"
)

// NewBreathingPattern creates a smooth sine-wave breathing animation between off
// and the given color.
func NewBreathingPattern(c Color, duration time.Duration, steps int) *Pattern {
	if steps < 4 {
		steps = 24
	}
	if duration <= 0 {
		duration = 2 * time.Second
	}
	frameDur := duration / time.Duration(steps)
	if frameDur < 10*time.Millisecond {
		frameDur = 20 * time.Millisecond
	}

	frames := make([]Frame, steps)
	for i := 0; i < steps; i++ {
		// Sine wave from 0 to 1 and back to 0
		angle := float64(i) / float64(steps) * 2 * math.Pi
		t := float32((math.Sin(angle-math.Pi/2) + 1.0) / 2.0)
		r := uint8(float32(c[0]) * t)
		g := uint8(float32(c[1]) * t)
		b := uint8(float32(c[2]) * t)
		frames[i] = Frame{
			Colors:     [][3]uint8{{r, g, b}},
			DurationMs: frameDur,
		}
	}

	return &Pattern{
		Loop:   true,
		Frames: frames,
	}
}

// NewPulsePattern creates a quick pulsing / blinking animation.
func NewPulsePattern(c Color, pulseDur, pauseDur time.Duration, count int) *Pattern {
	if pulseDur <= 0 {
		pulseDur = 200 * time.Millisecond
	}
	if pauseDur <= 0 {
		pauseDur = 300 * time.Millisecond
	}
	if count <= 0 {
		count = 3
	}

	var frames []Frame
	for i := 0; i < count; i++ {
		frames = append(frames,
			Frame{Colors: [][3]uint8{{c[0], c[1], c[2]}}, DurationMs: pulseDur},
			Frame{Colors: [][3]uint8{{0, 0, 0}}, DurationMs: pauseDur},
		)
	}

	return &Pattern{
		Loop:   false,
		Frames: frames,
	}
}

// NewRotatingPattern creates a rotating spinner animation for ringSize LEDs.
func NewRotatingPattern(c Color, ringSize int, period time.Duration) *Pattern {
	if ringSize < 1 {
		ringSize = 3
	}
	if period <= 0 {
		period = 600 * time.Millisecond
	}
	frameDur := period / time.Duration(ringSize)
	if frameDur < 20*time.Millisecond {
		frameDur = 20 * time.Millisecond
	}

	frames := make([]Frame, ringSize)
	for f := 0; f < ringSize; f++ {
		colors := make([][3]uint8, ringSize)
		for i := 0; i < ringSize; i++ {
			if i == f {
				// Primary active LED
				colors[i] = [3]uint8{c[0], c[1], c[2]}
			} else if (i+1)%ringSize == f {
				// Fading trail LED
				colors[i] = [3]uint8{c[0] / 4, c[1] / 4, c[2] / 4}
			} else {
				// Off
				colors[i] = [3]uint8{0, 0, 0}
			}
		}
		frames[f] = Frame{
			Colors:     colors,
			DurationMs: frameDur,
		}
	}

	return &Pattern{
		Loop:   true,
		Frames: frames,
	}
}

// NewVolumePattern creates a static volume meter pattern lighting up LEDs
// proportionally to volume (0..100).
func NewVolumePattern(volumePercent int, ringSize int) *Pattern {
	if ringSize < 1 {
		ringSize = 3
	}
	if volumePercent < 0 {
		volumePercent = 0
	} else if volumePercent > 100 {
		volumePercent = 100
	}

	activeCount := int(math.Round(float64(volumePercent) / 100.0 * float64(ringSize)))
	if volumePercent > 0 && activeCount == 0 {
		activeCount = 1
	}

	colors := make([][3]uint8, ringSize)
	for i := 0; i < ringSize; i++ {
		if i < activeCount {
			// Green volume indicator
			colors[i] = [3]uint8{100, 255, 100}
		} else {
			colors[i] = [3]uint8{0, 0, 0}
		}
	}

	return &Pattern{
		Loop: false,
		Frames: []Frame{
			{Colors: colors, DurationMs: 1500 * time.Millisecond},
		},
	}
}

// NewListeningPattern creates the Alice assistant listening breathing animation.
func NewListeningPattern(ringSize int) *Pattern {
	purple := Color{100, 50, 255}
	return NewBreathingPattern(purple, 1800*time.Millisecond, 20)
}

// NewProcessingPattern creates the Alice assistant thinking rotating animation.
func NewProcessingPattern(ringSize int) *Pattern {
	purple := Color{150, 50, 255}
	return NewRotatingPattern(purple, ringSize, 600*time.Millisecond)
}

// NewErrorPattern creates a red error pulse pattern.
func NewErrorPattern(ringSize int) *Pattern {
	red := Color{255, 0, 0}
	return NewPulsePattern(red, 150*time.Millisecond, 150*time.Millisecond, 4)
}

// GeneratePattern maps common semantic pattern names to autonomous pure Go animations.
func GeneratePattern(name string, ringSize int) *Pattern {
	if ringSize < 1 {
		ringSize = 3
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "alice_listening", "listening":
		return NewListeningPattern(ringSize)
	case "alice_thinking", "thinking", "processing":
		return NewProcessingPattern(ringSize)
	case "alice_speaking", "speaking":
		return NewBreathingPattern(Color{100, 50, 255}, 1200*time.Millisecond, 16)
	case "error":
		return NewErrorPattern(ringSize)
	case "mics_muted", "muted":
		return &Pattern{
			Loop: false,
			Frames: []Frame{
				{Colors: [][3]uint8{{255, 0, 0}}, DurationMs: 2 * time.Second},
			},
		}
	case "volume":
		return NewVolumePattern(50, ringSize)
	case "rotating", "spinner":
		return NewRotatingPattern(Color{100, 50, 255}, ringSize, 600*time.Millisecond)
	case "breathing", "breath":
		return NewBreathingPattern(Color{100, 50, 255}, 2*time.Second, 24)
	default:
		return nil
	}
}
