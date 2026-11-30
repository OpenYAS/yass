// Package device holds the registry of known Yandex Station models and
// helpers to map detection strings to model identifiers. The package is
// pure data: it never probes hardware and never invents capabilities.
package device

import (
	"sort"
	"strings"
	"unicode"

	"github.com/OpenYAS/yass/pkg/capability"
)

// Model identifiers used across YASS (HAL IDs, IPC responses, CLI flags).
const (
	ModelLite     = "station-lite"       // Yandex Station Lite (yandexmicro)
	ModelLite2    = "station-lite-2"     // Yandex Station Lite 2 (plum)
	ModelMini     = "station-mini"       // Yandex Station Mini 1 (yandexmini)
	ModelMini2    = "station-mini-2"     // Yandex Station Mini 2 (yandexmini_2)
	ModelMini3    = "station-mini-3"     // Yandex Station Mini 3 (bergamot)
	ModelMini3Pro = "station-mini-3-pro" // Yandex Station Mini 3 Pro (pickle)
	ModelMidi     = "station-midi"       // Yandex Station Midi (cucumber)
	ModelStation2 = "station-2"          // Yandex Station 2 (yandexmidi)
	ModelMax      = "station-max"        // Yandex Station Max (yandexstation_2 / yandexmax)
	ModelOrion    = "station-3"          // Yandex Station 3 (orion)
	ModelStreet   = "station-street"     // Yandex Station Street (mango)
	ModelGeneric  = "generic"            // generic Linux host, CI or emulator
	ModelMock     = "mock-station"       // built-in mock HAL
	ModelUnknown  = "unknown"            // detection failed
)

// Platform firmware identifiers as exposed by the devices.
const (
	PlatformYandexMicro = "yandexmicro"
	PlatformPlum        = "plum"
	PlatformYandexMini  = "yandexmini"
	PlatformYandexMini2 = "yandexmini_2"
	PlatformBergamot    = "bergamot"
	PlatformPickle      = "pickle"
	PlatformCucumber    = "cucumber"
	PlatformYandexMidi  = "yandexmidi"
	PlatformYandexMax   = "yandexmax"
	PlatformOrion       = "orion"
	PlatformMango       = "mango"
	PlatformGeneric     = "generic"
)

// Profile describes one known model: identity strings and the capability
// descriptor the bundled driver reports for it.
type Profile struct {
	ID           string
	Platform     string
	Name         string
	Aliases      []string // lowercase tokens accepted by Identify
	Capabilities capability.Device
}

type compiledAlias struct {
	phrase string
	words  []string
	id     string
}

var (
	cachedProfiles     = buildProfiles()
	cachedProfilesByID = make(map[string]Profile, len(cachedProfiles))
	cachedAliases      []compiledAlias
)

func init() {
	for _, p := range cachedProfiles {
		cachedProfilesByID[p.ID] = p
		for _, a := range p.Aliases {
			w := words(a)
			cachedAliases = append(cachedAliases, compiledAlias{
				phrase: strings.Join(w, " "),
				words:  w,
				id:     p.ID,
			})
		}
	}
	for _, a := range []string{"yandexstation", "station-1", "station1", "chiron", "duo-max", "station-duo-max"} {
		w := words(a)
		cachedAliases = append(cachedAliases, compiledAlias{
			phrase: strings.Join(w, " "),
			words:  w,
			id:     ModelUnknown,
		})
	}
}

// Profiles lists the models with bundled drivers. Capability lists reflect
// what the drivers actually implement today, not marketing specifications.
func Profiles() []Profile {
	return append([]Profile(nil), cachedProfiles...)
}

func buildProfiles() []Profile {
	return []Profile{
		{
			ID:       ModelLite,
			Platform: PlatformYandexMicro,
			Name:     "Yandex Station Lite",
			Aliases:  []string{"station-lite", "station lite", "yandexmicro", "station micro", "lite", "micro"},
			Capabilities: capability.Device{
				Model:    ModelLite,
				Platform: PlatformYandexMicro,
				Name:     "Yandex Station Lite",
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureLEDPatterns,
					capability.FeatureAudioVolume,
					capability.FeatureAudioMicGain,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureAudioAEC,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 3},
			},
		},
		{
			ID:       ModelLite2,
			Platform: PlatformPlum,
			Name:     "Yandex Station Lite 2",
			Aliases:  []string{"station-lite-2", "station lite2", "plum", "lite2", "lite 2", "station lite 2"},
			Capabilities: capability.Device{
				Model:    ModelLite2,
				Platform: PlatformPlum,
				Name:     "Yandex Station Lite 2",
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureAudioVolume,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureDisplayText,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 3, HasClock: true},
			},
		},
		{
			ID:       ModelMini,
			Platform: PlatformYandexMini,
			Name:     "Yandex Station Mini",
			Aliases:  []string{"station-mini", "station-mini-1", "yandexmini", "station mini", "station mini1", "mini", "mini1", "mini 1"},
			Capabilities: capability.Device{
				Model:    ModelMini,
				Platform: PlatformYandexMini,
				Name:     "Yandex Station Mini",
				// Buttons exist on the hardware but the interface is not
				// reverse-engineered yet, so input is not claimed.
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureAudioVolume,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 6},
			},
		},
		{
			ID:       ModelMini2,
			Platform: PlatformYandexMini2,
			Name:     "Yandex Station Mini 2",
			Aliases:  []string{"station-mini-2", "station-mini2", "yandexmini_2", "yandexmini2", "station mini 2", "station mini2", "mini2", "mini 2"},
			Capabilities: capability.Device{
				Model:    ModelMini2,
				Platform: PlatformYandexMini2,
				Name:     "Yandex Station Mini 2",
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureAudioVolume,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureAudioAEC,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 6},
			},
		},
		{
			ID:       ModelMini3,
			Platform: PlatformBergamot,
			Name:     "Yandex Station Mini 3",
			Aliases:  []string{"station-mini-3", "station mini3", "bergamot", "mini3", "mini 3"},
			Capabilities: capability.Device{
				Model:    ModelMini3,
				Platform: PlatformBergamot,
				Name:     "Yandex Station Mini 3",
				// Touch swipes (aw933xx, event1) emit EV_KEY 114/115/582; LED ring is
				// /dev/fb0 (6x1 BGR888, mirrored by bergamot:*:logo0..5); 32-seg sysfs clock
				// (bergamot:white:clock{A..G}{0..3}) is runtime-probed via sysfs.
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureAudioVolume,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureInputBtns,
					capability.FeatureDisplayText,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 6, HasClock: true},
			},
		},
		{
			ID:       ModelMini3Pro,
			Platform: PlatformPickle,
			Name:     "Yandex Station Mini 3 Pro",
			Aliases:  []string{"station-mini-3-pro", "pickle", "mini3pro", "mini-3-pro", "mini 3 pro", "station mini 3 pro"},
			Capabilities: capability.Device{
				Model:    ModelMini3Pro,
				Platform: PlatformPickle,
				Name:     "Yandex Station Mini 3 Pro",
				// Verified against pickle-system.ext4 (/etc/quasar-board, /etc/asound.conf,
				// /etc/hardvold.config, /etc/init.d/S94alsa): ALSA default playback (hw:0,0)
				// & loopback capture (hw:0,2), Master softvol/hardvold + 'speaker Acm8625
				// AMP mute status'. LED sysfs names, evdev keycodes and raw channel map lie
				// past the truncated image boundary and remain unverified/unclaimed.
				Features: []string{
					capability.FeatureAudioVolume,
					capability.FeatureAudioMute,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureSystemStats,
				},
			},
		},
		{
			ID:       ModelStreet,
			Platform: PlatformMango,
			Name:     "Yandex Station Street",
			Aliases:  []string{"station-street", "yandex station street", "mango"},
			Capabilities: capability.Device{
				Model:    ModelStreet,
				Platform: PlatformMango,
				Name:     "Yandex Station Street",
				Features: []string{
					capability.FeatureAudioVolume,
					capability.FeatureAudioMute,
					capability.FeatureAudioPlay,
					capability.FeatureSystemStats,
				},
			},
		},
		{
			ID:       ModelMidi,
			Platform: PlatformCucumber,
			Name:     "Yandex Station Midi",
			Aliases:  []string{"station-midi", "cucumber", "station midi", "midi"},
			Capabilities: capability.Device{
				Model:    ModelMidi,
				Platform: PlatformCucumber,
				Name:     "Yandex Station Midi",
				// Verified against cucumber firmware (dd7c72de3aa67fb8):
				// 96 kHz 8ch capture (mics[0..3] + refs[4..7]), 'Loopback PDM Gain'
				// (0..24), awinic_sar + mute evdev, cucumber RGB ring/logo, and
				// monochrome segmented front clock display.
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureDisplayText,
					capability.FeatureAudioVolume,
					capability.FeatureAudioMicGain,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureAudioAEC,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 24, LogoLEDs: 6, HasClock: true},
			},
		},
		{
			ID:       ModelStation2,
			Platform: PlatformYandexMidi,
			Name:     "Yandex Station 2",
			Aliases: []string{
				"station-2",
				"station2",
				"station 2",
				"yandexmidi",
				"yandex station midi",
				"yandex station 2",
				"yandex-station-gen2",
			},
			Capabilities: capability.Device{
				Model:    ModelStation2,
				Platform: PlatformYandexMidi,
				Name:     "Yandex Station 2",
				// Verified against primary firmware 0.369.1.46.4778263334 (yandex-station-midi-backup.zip):
				// ALSA default playback (hw:0,0 stereo), 7ch 48kHz capture (hw:0,2 mics[0..3]+refs[4..5]),
				// gowin_led_device /dev/fb0 (89x1 XRGB8888), and /dev/input/event0 (582/114/115/113/SW_MUTE 14).
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureAudioVolume,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureAudioAEC,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 89},
			},
		},
		{
			ID:       ModelMax,
			Platform: PlatformYandexMax,
			Name:     "Yandex Station Max",
			Aliases:  []string{"station-max", "yandexmax", "yandexstation_2", "station max", "max"},
			Capabilities: capability.Device{
				Model:    ModelMax,
				Platform: PlatformYandexMax,
				Name:     "Yandex Station Max",
				// Community-reported Max interfaces (quasar-daemon, msg 134950) plus
				// Android 9 kernel HAL contracts (OPENSTATION): ring via fb5, front
				// "YNDX LED screen" framebuffer (25x16, runtime-probed), panel 582 +
				// SW_MUTE_DEVICE, rotary 104/109, direct /dev/snd/controlC0 mixer
				// (with software fallback) and 16ch/48kHz /dev/snd/pcmC0D1c capture
				// (mics[0..6] + loopback refs[8..11]). Automated tests do not
				// certify hardware or firmware compatibility.
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureDisplayText,
					capability.FeatureAudioVolume,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureAudioAEC,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 24},
			},
		},
		{
			ID:       ModelOrion,
			Platform: PlatformOrion,
			Name:     "Yandex Station 3",
			Aliases:  []string{"station-3", "station3", "orion", "yandex-station3"},
			Capabilities: capability.Device{
				Model:    ModelOrion,
				Platform: PlatformOrion,
				Name:     "Yandex Station 3",
				// Community-verified on device (orion(1).md, 2026-10-24) and
				// orion-system.ext4 (/etc/asound.conf, /etc/init.d/S31animation):
				// 36-px addressable ring via sysfs (with ledfb trigger guard),
				// 21x12 "YNDX LED screen" framebuffer display (15 Hz refresh),
				// mic mute switch with SW_MUTE, panel buttons (KEY 581/582) plus
				// outer ABS_X rotary volume groove (0..992, 1/20 turn per step),
				// 3-amp mute controls and 13ch/96kHz mroute mics[0..5]+refs[6..10].
				// The RGBW ambilight strip and ZigBee remain unimplemented.
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureLEDRing,
					capability.FeatureDisplayText,
					capability.FeatureAudioVolume,
					capability.FeatureAudioMicGain,
					capability.FeatureAudioPlay,
					capability.FeatureAudioCap,
					capability.FeatureAudioRawCap,
					capability.FeatureAudioAEC,
					capability.FeatureInputBtns,
					capability.FeatureInputMicSw,
					capability.FeatureSystemStats,
				},
				Topology: capability.Topology{RingLEDs: 36},
			},
		},
		{
			ID:       ModelGeneric,
			Platform: PlatformGeneric,
			Name:     "Generic Linux host / emulator",
			Aliases:  []string{"generic", "default", "mock", "emulator"},
			Capabilities: capability.Device{
				Model:    ModelGeneric,
				Platform: PlatformGeneric,
				Name:     "Generic Linux host / emulator",
				Features: []string{
					capability.FeatureLEDRGB,
					capability.FeatureAudioVolume,
					capability.FeatureSystemStats,
				},
			},
		},
	}
}

// ProfileByID returns the profile with the given model ID, if known.
func ProfileByID(id string) (Profile, bool) {
	p, ok := cachedProfilesByID[strings.ToLower(strings.TrimSpace(id))]
	return p, ok
}

// Identify maps a free-form detection string to a bundled model. Aliases
// match complete words (hyphens, underscores and NULs are separators), with
// the most specific alias taking precedence. Unknown variants fail closed.
func Identify(s string) string {
	id, _ := identify(s)
	return id
}

// IsUnsupported distinguishes an explicitly recognized but unsupported model
// or variant from an unrelated host string. Detection must not override this
// evidence with a weaker sysfs or sound-card hint.
func IsUnsupported(s string) bool {
	id, recognized := identify(s)
	return recognized && id == ModelUnknown
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

func matchWords(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func identify(s string) (string, bool) {
	tokens := words(s)
	if len(tokens) == 0 {
		return ModelUnknown, false
	}
	joinedTokens := strings.Join(tokens, " ")

	bestID := ModelUnknown
	recognized, blocked := false, false
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		localID, localSize, localEnd := ModelUnknown, 0, i
		for _, a := range cachedAliases {
			// Development aliases are accepted only as a complete input.
			if (a.phrase == "default" || a.phrase == "mock" || a.phrase == "emulator") && joinedTokens != a.phrase {
				continue
			}
			if i+len(a.words) > len(tokens) || !matchWords(tokens[i:i+len(a.words)], a.words) {
				continue
			}
			size := len(a.phrase)
			if size > localSize {
				localID, localSize, localEnd = a.id, size, i+len(a.words)
			}
		}
		if localSize > 0 {
			recognized = true
			if localID == ModelUnknown || (localEnd < len(tokens) && variantWord(tokens[localEnd])) {
				blocked = true
			}
			if bestID != ModelUnknown && localID != bestID {
				// Specificity resolves overlapping aliases, not separate,
				// contradictory identities such as "plum orion".
				blocked = true
			}
			bestID = localID
			// Do not re-interpret words inside the chosen alias.
			i = localEnd - 1
			continue
		}
		// Recognize future compact identifiers without matching substrings:
		// mini4, yandexmini_4, lite3, cucumber2, station4, etc. The exact
		// supported identifiers above have already been handled.
		for _, prefix := range []string{"yandexmini", "yandexmicro", "yandexmidi", "yandexstation", "yandexmax", "mini", "micro", "lite", "midi", "max", "station", "bergamot", "cucumber", "plum", "pickle", "orion", "mango", "chiron"} {
			if token == prefix || (strings.HasPrefix(token, prefix) && variantWord(strings.TrimPrefix(token, prefix))) {
				recognized, blocked = true, true
			}
		}
	}
	if blocked {
		return ModelUnknown, true
	}
	if bestID != ModelUnknown {
		return bestID, true
	}
	// Weak legacy Mini hints are used only in the absence of model evidence.
	// AML-AUGESOUND is shared across boards and is deliberately not a hint.
	for _, token := range tokens {
		if token == "audiocodec" || token == "sun8i" || token == "rk3308" {
			return ModelMini, false
		}
	}
	return ModelUnknown, recognized
}

func variantWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if unicode.IsNumber(r) {
			return true
		}
		break
	}
	switch s {
	case "pro", "plus", "ultra", "new", "next", "future", "gen", "generation", "rev", "revision":
		return true
	}
	return false
}

// ModelIDs returns all known model identifiers in stable order.
func ModelIDs() []string {
	var out []string
	for _, p := range Profiles() {
		out = append(out, p.ID)
	}
	sort.Strings(out)
	return out
}
