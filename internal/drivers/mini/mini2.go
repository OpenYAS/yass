package mini

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

const (
	defaultLedRoot   = "/sys/class/leds"
	defaultDTRoot    = "/proc/device-tree"
	defaultInputRoot = "/sys/class/input"
)

type hwProbe struct {
	forceMini2 bool
	ledRoot    string
	dtRoot     string
	inputRoot  string
	fileStat   func(path string) bool
	clockOut   func(node, value string) error
}

func (p hwProbe) leds() string {
	if p.ledRoot != "" {
		return p.ledRoot
	}
	return defaultLedRoot
}

func (p hwProbe) dt() string {
	if p.dtRoot != "" {
		return p.dtRoot
	}
	return defaultDTRoot
}

func (p hwProbe) input() string {
	if p.inputRoot != "" {
		return p.inputRoot
	}
	return defaultInputRoot
}

func (p hwProbe) hasFile(path string) bool {
	if p.fileStat != nil {
		return p.fileStat(path)
	}
	_, err := os.Stat(path)
	return err == nil
}

// detectMini2 distinguishes Mini 2 (yandexmini_2: YNDX-00020 with clock /
// YNDX-00021 without clock) from Mini 1 (yandexmini) via Mini 2 sysfs LED
// nodes or device-tree identifiers.
func detectMini2(p hwProbe) (isMini2 bool, hasClock bool) {
	if p.hasFile(filepath.Join(p.leds(), "mini2:white:clockA1", "brightness")) {
		return true, true
	}
	if p.hasFile(filepath.Join(p.leds(), "mini2:red:ring1", "brightness")) {
		return true, false
	}
	for _, dtFile := range []string{"compatible", "amlogic-dt-id"} {
		raw, err := os.ReadFile(filepath.Join(p.dt(), dtFile))
		if err != nil {
			continue
		}
		norm := strings.ToLower(strings.ReplaceAll(string(raw), "\x00", " "))
		if strings.Contains(norm, "mini2") {
			return true, false
		}
	}
	if p.forceMini2 {
		return true, false
	}
	return false, false
}

func isHeadphoneJack(name string) bool {
	low := strings.ToLower(name)
	return strings.Contains(low, "headphone") || strings.Contains(low, "jack")
}

func isMini2MuteDevice(dev evdev.SysfsDevice) bool {
	if isHeadphoneJack(dev.Name) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(dev.Name))
	nameMatch := false
	switch low {
	case "mute", "gpio-keys", "gpio_keys", "gpio-keys-polled", "gpio_keys_polled":
		nameMatch = true
	default:
		nameMatch = strings.Contains(low, "mute")
	}
	if !nameMatch {
		return false
	}
	if dev.HasEV && !dev.SupportsEVSwitch() && !dev.SupportsEVKey() {
		return false
	}
	// If the device advertises EV_SW / capabilities/sw, require SW_MUTE_DEVICE (14).
	if (dev.HasSW || dev.SupportsEVSwitch()) && !dev.SupportsSwitch(14) {
		return false
	}
	return true
}

func isMini2TouchDevice(dev evdev.SysfsDevice) bool {
	if isHeadphoneJack(dev.Name) || isMini2MuteDevice(dev) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(dev.Name))
	nameMatch := false
	for _, kw := range []string{"cy8", "mbr31", "cypress", "awinic_sar"} {
		if strings.Contains(low, kw) {
			nameMatch = true
			break
		}
	}
	if !nameMatch {
		return false
	}
	if dev.HasEV && (!dev.SupportsEVKey() || (dev.HasKey && !dev.HasAnyKey())) {
		return false
	}
	return true
}

func newMini2Audio(lg *log.Logger) *alsa.Audio {
	// Verified in yandexmini_2 (30bf8d0aded1d62d):
	// /etc/asound.conf type multi merges hw:0,1 ch 0,2,4,6 (4 mics) and
	// hw:0,0 ch 0,1 (2 speaker loopback refs) into 6ch @ 48 kHz S16_LE.
	return alsa.New(alsa.Config{
		PlaybackDevice:        "default",
		DefaultRate:           48000,
		DefaultCh:             2,
		Chime:                 audio.ChimeActivation,
		CaptureDevice:         "default",
		CaptureRate:           48000,
		CaptureChannels:       6,
		CaptureOutputRate:     16000,
		CaptureOutputChannels: 1,
		CaptureTransform:      alsa.DecimateTo16kMono(48000, 6, []int{0, 1, 2, 3}),
		RawCaptureDevice:      "default",
		RawCaptureRate:        48000,
		RawCaptureChannels:    6,
		RawCaptureTransform:   alsa.ChannelPicker(6, []int{0, 1, 2, 3}),
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   4,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ch,
		},
		AECDevice:   "default",
		AECRate:     48000,
		AECChannels: 6,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   6,
			Format:     "S16_LE",
			Layout:     hal.LayoutMicsLoopback6Ch,
		},
	}, lg)
}

func newMini2Input(lg *log.Logger, inputRoot string) *evdev.MultiInput {
	in := evdev.NewMultiInput(16)
	if touchDev, ok := evdev.FindMatchingDevice(inputRoot, isMini2TouchDevice); ok {
		in.Add(evdev.New(lg, touchDev.Path, in.Channel(), nil, evdev.WithActionKey582()))
	} else {
		lg.Printf("[station-mini] mini2 capacitive touch input device not found in sysfs")
	}
	if muteDev, ok := evdev.FindMatchingDevice(inputRoot, isMini2MuteDevice); ok {
		in.Add(evdev.New(lg, muteDev.Path, in.Channel(), nil, evdev.WithSwitchMute(), evdev.WithMuteState(in.SetMuteState)))
	} else {
		lg.Printf("[station-mini] mini2 mute input device not found in sysfs")
	}
	return in
}

func withFeatures(caps capability.Device, hasClock bool, extra ...string) capability.Device {
	seen := make(map[string]bool, len(caps.Features)+len(extra))
	merged := make([]string, 0, len(caps.Features)+len(extra))
	for _, f := range caps.Features {
		if !seen[f] {
			seen[f] = true
			merged = append(merged, f)
		}
	}
	for _, f := range extra {
		if !seen[f] {
			seen[f] = true
			merged = append(merged, f)
		}
	}
	caps.Features = merged
	caps.Topology.HasClock = hasClock
	return caps.Normalize()
}
