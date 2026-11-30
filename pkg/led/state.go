package led

import "strings"

// NamedState is a semantic LED state shared by all models. Drivers map it
// to device-specific colors or firmware patterns.
type NamedState string

// Semantic LED states understood by hal.LedController.SetState.
const (
	StateIdle      NamedState = "idle"
	StateListening NamedState = "listening"
	StateThinking  NamedState = "thinking"
	StateSpeaking  NamedState = "speaking"
	StateMuted     NamedState = "muted"
	StateVolume    NamedState = "volume"
	StateError     NamedState = "error"
	StateOff       NamedState = "off"
)

// Color is an RGB triple.
type Color [3]uint8

// Named state colors shared by the bundled station drivers. Values were
// taken from the stock firmware LED files (Alice purple for listening,
// red for muted/error, green for volume feedback).
var stateColors = map[NamedState]Color{
	StateListening: {100, 50, 255},
	StateThinking:  {150, 50, 255},
	StateSpeaking:  {100, 50, 255},
	StateMuted:     {255, 0, 0},
	StateVolume:    {100, 255, 100},
	StateError:     {255, 0, 0},
	StateOff:       {0, 0, 0},
	StateIdle:      {0, 0, 0},
}

// StateColor returns the color used for a named state on all bundled
// drivers, and whether the state name is known.
func StateColor(state NamedState) (Color, bool) {
	c, ok := stateColors[state]
	return c, ok
}

// ParseState converts a free-form state string (as accepted by
// hal.LedController.SetState) into a NamedState. Unknown names map to
// StateOff.
func ParseState(s string) NamedState {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "listening":
		return StateListening
	case "thinking":
		return StateThinking
	case "speaking":
		return StateSpeaking
	case "muted":
		return StateMuted
	case "volume":
		return StateVolume
	case "error":
		return StateError
	case "off", "idle", "":
		return StateOff
	default:
		return StateOff
	}
}

// SetState applies a named state by writing its color to target.
func SetState(target Target, state NamedState) error {
	c, ok := stateColors[state]
	if !ok {
		c = stateColors[StateOff]
	}
	return target.SetRGB(c[0], c[1], c[2])
}
