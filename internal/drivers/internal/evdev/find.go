package evdev

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const defaultSysfsInputRoot = "/sys/class/input"

// SysfsDevice describes one /sys/class/input/eventN sysfs entry, including
// optional Linux input capabilities exported under device/capabilities/{ev,key,sw}.
type SysfsDevice struct {
	idx      int
	evName   string
	Path     string
	Name     string
	HasEV    bool
	EV       uint64
	HasKey   bool
	KeysMask string
	HasSW    bool
	SW       uint64
}

// SupportsEVKey reports whether device/capabilities/ev advertises EV_KEY.
func (d SysfsDevice) SupportsEVKey() bool {
	return d.HasEV && (d.EV&(1<<evTypeKey)) != 0
}

// SupportsEVSwitch reports whether device/capabilities/ev advertises EV_SW.
func (d SysfsDevice) SupportsEVSwitch() bool {
	return d.HasEV && (d.EV&(1<<evTypeSwitch)) != 0
}

// SupportsSwitch reports whether device/capabilities/sw advertises switch code.
func (d SysfsDevice) SupportsSwitch(code uint16) bool {
	return code < 64 && d.HasSW && (d.SW&(1<<uint(code))) != 0
}

// HasAnyKey reports whether device/capabilities/key contains at least one set bit.
func (d SysfsDevice) HasAnyKey() bool {
	if !d.HasKey {
		return false
	}
	for _, field := range strings.Fields(d.KeysMask) {
		v, err := strconv.ParseUint(field, 16, 64)
		if err == nil && v != 0 {
			return true
		}
	}
	return false
}

func readSysfsHex(path string) (uint64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(strings.TrimSpace(string(raw)))
	if len(fields) == 0 {
		return 0, false
	}
	// Linux input bitmaps are space-separated unsigned long hex words ordered
	// most-significant word first; low bits (< 64 switches / EV types) live in the last word.
	v, err := strconv.ParseUint(fields[len(fields)-1], 16, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func scanSysfsInput(sysfsInputRoot string) []SysfsDevice {
	if sysfsInputRoot == "" {
		sysfsInputRoot = defaultSysfsInputRoot
	}
	entries, err := os.ReadDir(sysfsInputRoot)
	if err != nil {
		return nil
	}
	var devs []SysfsDevice
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "event") {
			continue
		}
		num, err := strconv.Atoi(strings.TrimPrefix(name, "event"))
		if err != nil || num < 0 {
			continue
		}
		devDir := filepath.Join(sysfsInputRoot, name, "device")
		raw, err := os.ReadFile(filepath.Join(devDir, "name"))
		if err != nil {
			continue
		}
		d := SysfsDevice{
			idx:    num,
			evName: name,
			Path:   "/dev/input/" + name,
			Name:   strings.TrimSpace(string(raw)),
		}
		capsDir := filepath.Join(devDir, "capabilities")
		if ev, ok := readSysfsHex(filepath.Join(capsDir, "ev")); ok {
			d.HasEV = true
			d.EV = ev
		}
		if keyRaw, err := os.ReadFile(filepath.Join(capsDir, "key")); err == nil {
			d.HasKey = true
			d.KeysMask = strings.TrimSpace(string(keyRaw))
		}
		if sw, ok := readSysfsHex(filepath.Join(capsDir, "sw")); ok {
			d.HasSW = true
			d.SW = sw
		}
		devs = append(devs, d)
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].idx < devs[j].idx })
	return devs
}

// FindMatchingDevice scans sysfsInputRoot (default "/sys/class/input") for eventN
// entries in ascending numeric order and returns the first device satisfying match.
func FindMatchingDevice(sysfsInputRoot string, match func(dev SysfsDevice) bool) (SysfsDevice, bool) {
	if match == nil {
		return SysfsDevice{}, false
	}
	for _, dev := range scanSysfsInput(sysfsInputRoot) {
		if match(dev) {
			return dev, true
		}
	}
	return SysfsDevice{}, false
}

// FindMatching scans sysfsInputRoot (default "/sys/class/input") for eventN
// entries in ascending numeric order and returns "/dev/input/eventN" for the
// first device whose trimmed sysfs name satisfies match.
func FindMatching(sysfsInputRoot string, match func(devName string) bool) (string, bool) {
	if match == nil {
		return "", false
	}
	dev, ok := FindMatchingDevice(sysfsInputRoot, func(d SysfsDevice) bool {
		return match(d.Name)
	})
	return dev.Path, ok
}

// FindByName searches sysfsInputRoot (default "/sys/class/input") and returns
// "/dev/input/eventN" for the first matching candidate in priority order
// (case-insensitive).
func FindByName(sysfsInputRoot string, exactNames ...string) (string, bool) {
	if len(exactNames) == 0 {
		return "", false
	}
	devs := scanSysfsInput(sysfsInputRoot)
	for _, want := range exactNames {
		for _, dev := range devs {
			if strings.EqualFold(dev.Name, want) {
				return dev.Path, true
			}
		}
	}
	return "", false
}
