package evdev

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSysfsInputDevice(t *testing.T, root, eventDir, name string) {
	t.Helper()
	p := filepath.Join(root, eventDir, "device")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "name"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindByName_AndFindMatching(t *testing.T) {
	root := t.TempDir()
	writeSysfsInputDevice(t, root, "event10", "mute")
	writeSysfsInputDevice(t, root, "event2", "awinic_sar")
	writeSysfsInputDevice(t, root, "event0", "AML-AUGESOUND Headphones")
	// Non-event entries and unreadable nodes must be ignored.
	if err := os.MkdirAll(filepath.Join(root, "input0"), 0o755); err != nil {
		t.Fatal(err)
	}

	if got, ok := FindByName(root, "awinic_sar"); !ok || got != "/dev/input/event2" {
		t.Fatalf("awinic_sar = (%q, %v), want (/dev/input/event2, true)", got, ok)
	}
	if got, ok := FindByName(root, "MUTE"); !ok || got != "/dev/input/event10" {
		t.Fatalf("mute = (%q, %v), want (/dev/input/event10, true)", got, ok)
	}
	// Candidate priority wins over numeric event order.
	if got, ok := FindByName(root, "awinic_sar", "AML-AUGESOUND Headphones"); !ok || got != "/dev/input/event2" {
		t.Fatalf("priority = (%q, %v), want (/dev/input/event2, true)", got, ok)
	}
	if got, ok := FindMatching(root, func(name string) bool {
		return !strings.Contains(strings.ToLower(name), "headphone")
	}); !ok || got != "/dev/input/event2" {
		t.Fatalf("numeric order skip headphones = (%q, %v), want (/dev/input/event2, true)", got, ok)
	}
	if got, ok := FindByName(root, "nonexistent"); ok || got != "" {
		t.Fatalf("nonexistent = (%q, %v), want (\"\", false)", got, ok)
	}
	if got, ok := FindByName(filepath.Join(root, "missing"), "mute"); ok || got != "" {
		t.Fatalf("missing root = (%q, %v), want (\"\", false)", got, ok)
	}
}

func TestFindMatchingDevice_Capabilities(t *testing.T) {
	root := t.TempDir()
	// event0: gpio-keys with only SW_HEADPHONE_INSERT (bit 2 = 0x4)
	writeSysfsInputDevice(t, root, "event0", "gpio-keys")
	if err := os.MkdirAll(filepath.Join(root, "event0", "device", "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "event0", "device", "capabilities", "ev"), []byte("21\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "event0", "device", "capabilities", "sw"), []byte("4\n"), 0o644)

	// event1: gpio-keys with SW_MUTE_DEVICE (bit 14 = 0x4000)
	writeSysfsInputDevice(t, root, "event1", "gpio-keys")
	if err := os.MkdirAll(filepath.Join(root, "event1", "device", "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "event1", "device", "capabilities", "ev"), []byte("23\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "event1", "device", "capabilities", "sw"), []byte("4000\n"), 0o644)

	dev, ok := FindMatchingDevice(root, func(d SysfsDevice) bool {
		return d.Name == "gpio-keys" && d.SupportsEVSwitch() && d.SupportsSwitch(swMute)
	})
	if !ok || dev.Path != "/dev/input/event1" {
		t.Fatalf("FindMatchingDevice(SW_MUTE_DEVICE) = (%+v, %v), want /dev/input/event1", dev, ok)
	}
}
