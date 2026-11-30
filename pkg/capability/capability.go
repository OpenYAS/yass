// Package capability contains model-independent capability contracts:
// the feature identifier vocabulary and the device descriptor that
// adapters report to applications.
package capability

import (
	"slices"
	"strings"
)

// APIVersion is the version of the capability contract itself. It is
// bumped whenever the meaning of existing feature IDs changes.
const APIVersion = "1.0"

// Feature identifiers. An adapter lists a feature only when the
// capability was verified on that model; absence is never inferred.
const (
	FeatureLEDRGB       = "led.rgb"             // arbitrary color via SetRGB
	FeatureLEDRing      = "led.ring"            // LED ring present
	FeatureLEDPatterns  = "led.patterns"        // named firmware patterns
	FeatureAudioVolume  = "audio.volume"        // software or hardware mixer
	FeatureAudioMute    = "audio.mute"          // hardware mute control
	FeatureAudioMicGain = "audio.mic_gain"      // hardware microphone input gain control
	FeatureAudioPlay    = "audio.playback"      // PCM/WAV playback
	FeatureAudioCap     = "audio.capture"       // microphone capture
	FeatureAudioRawCap  = "audio.raw_capture"   // raw multichannel microphone capture
	FeatureAudioAEC     = "audio.aec_reference" // hardware loopback / AEC reference capture
	FeatureInputBtns    = "input.buttons"       // physical/touch buttons
	FeatureInputMicSw   = "input.mic_switch"    // hardware microphone switch
	FeatureDisplayText  = "display.text"        // text display (clock/matrix)
	FeatureSystemStats  = "system.stats"        // uptime/load/memory metrics
)

// Topology is physical device geometry; unknown values remain zero.
type Topology struct {
	RingLEDs int  `json:"ring_leds"`
	LogoLEDs int  `json:"logo_leds"`
	HasClock bool `json:"has_clock"`
}

// Device describes only the verified capabilities of a concrete adapter.
type Device struct {
	APIVersion string   `json:"api_version"`
	Model      string   `json:"model"`
	Platform   string   `json:"platform"`
	Name       string   `json:"name,omitempty"`
	Features   []string `json:"features"`
	Topology   Topology `json:"topology"`
}

// Has reports whether the feature list contains the given identifier.
func (d Device) Has(feature string) bool { return slices.Contains(d.Features, feature) }

// Normalize removes invalid and repeated feature keys without inventing
// support, and fills in the API version.
func (d Device) Normalize() Device {
	if d.APIVersion == "" {
		d.APIVersion = APIVersion
	}
	seen := map[string]struct{}{}
	features := make([]string, 0, len(d.Features))
	for _, f := range d.Features {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		features = append(features, f)
	}
	slices.Sort(features)
	d.Features = features
	return d
}
