// Package led implements the .led animation format, a shared semantic
// state to color mapping, and a concurrency-safe animation player.
//
// The .led format is the text pattern format used by the stock firmware
// of Yandex Station devices: each non-comment line holds whitespace-
// separated RGB hex colors followed by a frame duration in milliseconds.
// The grammar was recovered by observing shipped pattern files; the
// "smooth" directive is parsed but its exact firmware semantics are
// unknown, so the player does not interpolate frames.
package led

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// Parser limits. Pattern files are trusted in normal operation (they ship
// with the firmware), but PlayPatternData accepts data from applications,
// so parsing must be bounded.
const (
	// DefaultMaxFrames is the default limit on the number of frames.
	DefaultMaxFrames = 4096
	// DefaultMaxColors is the default limit on colors per frame.
	DefaultMaxColors = 512
	// DefaultMaxBytes is the default limit on the total input size.
	DefaultMaxBytes = 1 << 20 // 1 MiB
)

// Limits bounds the resource consumption of the pattern parser.
type Limits struct {
	MaxFrames int
	MaxColors int
	MaxBytes  int64
}

func (l Limits) withDefaults() Limits {
	if l.MaxFrames <= 0 {
		l.MaxFrames = DefaultMaxFrames
	}
	if l.MaxColors <= 0 {
		l.MaxColors = DefaultMaxColors
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultMaxBytes
	}
	return l
}

// Frame describes one animation frame: the color of every LED and how
// long the frame is shown.
type Frame struct {
	Colors     [][3]uint8
	DurationMs time.Duration
}

// Pattern is a parsed animation: a frame sequence plus directives.
type Pattern struct {
	Loop               bool
	Smooth             int // parsed but not applied; firmware semantics unknown
	NoSizeOptimization bool
	Frames             []Frame
}

// ParsePattern parses a .led pattern from r using the default limits.
func ParsePattern(r io.Reader) (*Pattern, error) {
	return ParsePatternWithLimits(r, Limits{})
}

// ParsePatternWithLimits parses a .led pattern enforcing the given limits.
// It returns an error instead of allocating unbounded memory on hostile
// input.
func ParsePatternWithLimits(r io.Reader, lim Limits) (*Pattern, error) {
	lim = lim.withDefaults()
	// Read one byte past the limit so oversize input is detected exactly.
	data, err := io.ReadAll(io.LimitReader(r, lim.MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > lim.MaxBytes {
		return nil, fmt.Errorf("pattern exceeds %d bytes", lim.MaxBytes)
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), lim.MaxColors*8+64)

	pat := &Pattern{Frames: make([]Frame, 0)}
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}

		switch {
		case line == "loop":
			pat.Loop = true
			continue
		case line == "no_size_optimization":
			pat.NoSizeOptimization = true
			continue
		case strings.HasPrefix(line, "smooth"):
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				if s, err := strconv.Atoi(parts[1]); err == nil && s >= 0 {
					pat.Smooth = s
				}
			}
			continue
		}

		if len(pat.Frames) >= lim.MaxFrames {
			return nil, fmt.Errorf("line %d: too many frames (limit %d)", lineNum, lim.MaxFrames)
		}

		// Frame line: N hex colors followed by a duration in milliseconds.
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		durStr := fields[len(fields)-1]
		durMs, err := strconv.ParseInt(durStr, 10, 64)
		if err != nil || durMs < 0 || durMs > int64((1<<63-1)/time.Millisecond) {
			return nil, fmt.Errorf("line %d: invalid frame duration %q", lineNum, durStr)
		}
		if durMs == 0 {
			durMs = 20 // firmware default for zero-duration frames
		}

		colorFields := fields[:len(fields)-1]
		if len(colorFields) > lim.MaxColors {
			return nil, fmt.Errorf("line %d: too many colors (limit %d)", lineNum, lim.MaxColors)
		}
		colors := make([][3]uint8, len(colorFields))
		for i, cf := range colorFields {
			cf = strings.TrimPrefix(cf, "#")
			if len(cf) != 6 {
				return nil, fmt.Errorf("line %d, color %d: invalid hex color %q (expected 6 chars)", lineNum, i, cf)
			}
			raw, err := strconv.ParseUint(cf, 16, 32)
			if err != nil {
				return nil, fmt.Errorf("line %d, color %d: hex decode error: %w", lineNum, i, err)
			}
			colors[i] = [3]uint8{uint8(raw >> 16), uint8(raw >> 8), uint8(raw)}
		}

		pat.Frames = append(pat.Frames, Frame{
			Colors:     colors,
			DurationMs: time.Duration(durMs) * time.Millisecond,
		})
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(pat.Frames) == 0 {
		return nil, errors.New("empty .led pattern: no frames found")
	}
	return pat, nil
}

// InterpolateRGB linearly interpolates between two colors. t is clamped
// to [0,1].
func InterpolateRGB(c1, c2 [3]uint8, t float32) [3]uint8 {
	if t <= 0 {
		return c1
	}
	if t >= 1 {
		return c2
	}
	r := uint8(float32(c1[0])*(1.0-t) + float32(c2[0])*t)
	g := uint8(float32(c1[1])*(1.0-t) + float32(c2[1])*t)
	b := uint8(float32(c1[2])*(1.0-t) + float32(c2[2])*t)
	return [3]uint8{r, g, b}
}
