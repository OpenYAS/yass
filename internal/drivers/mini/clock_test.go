package mini

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

func writeMockFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMini2ClockDisplay_RenderAndClear(t *testing.T) {
	written := make(map[string]string)
	d := newClockDisplay(nil, "")
	d.WriteNode = func(node, value string) error {
		written[node] = value
		return nil
	}
	if !d.IsAvailable() {
		t.Fatal("expected IsAvailable true with test writer")
	}

	if err := d.SetText("12:34"); err != nil {
		t.Fatalf("SetText(12:34): %v", err)
	}
	if written["mini2:white:clockB1"] != "255" || written["mini2:white:clockA1"] != "0" {
		t.Fatalf("unexpected digit 1 for '1': B1=%s A1=%s", written["mini2:white:clockB1"], written["mini2:white:clockA1"])
	}
	if written["mini2:white:clockPLUS1"] != "255" || written["mini2:white:clockPLUS2"] != "255" || written["mini2:white:clockMINUS"] != "0" {
		t.Fatalf("unexpected colon nodes: PLUS1=%s PLUS2=%s MINUS=%s",
			written["mini2:white:clockPLUS1"], written["mini2:white:clockPLUS2"], written["mini2:white:clockMINUS"])
	}
	if written["mini2:white:clockDEGREE"] != "0" {
		t.Fatalf("expected DEGREE=0 for 12:34, got %s", written["mini2:white:clockDEGREE"])
	}

	// "+5°" center '+' turns on PLUS1, PLUS2 and MINUS plus DEGREE.
	if err := d.SetText(" 2+5 °"); err != nil {
		t.Fatalf("SetText( 2+5 °): %v", err)
	}
	if written["mini2:white:clockPLUS1"] != "255" || written["mini2:white:clockPLUS2"] != "255" ||
		written["mini2:white:clockMINUS"] != "255" || written["mini2:white:clockDEGREE"] != "255" {
		t.Fatalf("unexpected +5° extras: PLUS1=%s PLUS2=%s MINUS=%s DEGREE=%s",
			written["mini2:white:clockPLUS1"], written["mini2:white:clockPLUS2"],
			written["mini2:white:clockMINUS"], written["mini2:white:clockDEGREE"])
	}

	if err := d.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if written["mini2:white:clockPLUS1"] != "0" || written["mini2:white:clockMINUS"] != "0" || written["mini2:white:clockDEGREE"] != "0" {
		t.Fatalf("expected extras cleared, got PLUS1=%s MINUS=%s DEGREE=%s",
			written["mini2:white:clockPLUS1"], written["mini2:white:clockMINUS"], written["mini2:white:clockDEGREE"])
	}
}

func TestMini2Probe_Variants(t *testing.T) {
	t.Run("YNDX-00021 clockless via DT", func(t *testing.T) {
		ledRoot := t.TempDir()
		dtRoot := t.TempDir()
		inRoot := t.TempDir()

		writeMockFile(t, filepath.Join(dtRoot, "compatible"), "yandex,station-mini2-evt2\x00")
		writeMockFile(t, filepath.Join(inRoot, "event1", "device", "name"), "AML-AUGESOUND Headphones\n")
		writeMockFile(t, filepath.Join(inRoot, "event0", "device", "name"), "cy8cmbr3108\n")
		writeMockFile(t, filepath.Join(inRoot, "event2", "device", "name"), "gpio-keys\n")

		st, err := newStation(testOptions(), hwProbe{ledRoot: ledRoot, dtRoot: dtRoot, inputRoot: inRoot})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()

		if st.ID() != device.ModelMini2 || st.Platform() != device.PlatformYandexMini2 || st.Name() != "Yandex Station Mini 2" {
			t.Fatalf("Mini 2 identity mismatch: id=%q platform=%q name=%q", st.ID(), st.Platform(), st.Name())
		}
		if info := st.System().Info(); info.Model != device.ModelMini2 || info.Platform != device.PlatformYandexMini2 {
			t.Fatalf("Mini 2 System().Info() mismatch: %+v", info)
		}

		caps := st.Capabilities().Normalize()
		if !caps.Has(capability.FeatureAudioRawCap) || !caps.Has(capability.FeatureAudioAEC) {
			t.Fatalf("expected raw capture and AEC capabilities on Mini 2: %v", caps.Features)
		}
		if !caps.Has(capability.FeatureInputBtns) || !caps.Has(capability.FeatureInputMicSw) {
			t.Fatalf("expected input button/mic switch capabilities on Mini 2: %v", caps.Features)
		}
		if caps.Has(capability.FeatureDisplayText) || caps.Topology.HasClock {
			t.Fatalf("clockless YNDX-00021 must not claim display clock: %+v", caps.Topology)
		}
		if st.Display().IsAvailable() {
			t.Fatal("clockless YNDX-00021 Display().IsAvailable() must be false")
		}
		if err := st.Display().SetText("12:00"); err != hal.ErrUnsupported {
			t.Fatalf("expected ErrUnsupported, got %v", err)
		}
		if mc := st.Audio().(hal.MultichannelAudioController); !mc.AECReferenceAvailable() {
			t.Fatal("expected AECReferenceAvailable true on Mini 2")
		}
		if st.multiIn == nil || st.multiIn.Count() != 2 {
			t.Fatalf("expected 2 non-headphone evdev listeners, got multiIn=%v", st.multiIn)
		}
	})

	t.Run("YNDX-00020 with clock sysfs", func(t *testing.T) {
		ledRoot := "/mock/sys/class/leds"
		dtRoot := t.TempDir()
		inRoot := t.TempDir()
		clockProbe := filepath.Join(ledRoot, "mini2:white:clockA1", "brightness")
		written := make(map[string]string)

		st, err := newStation(testOptions(), hwProbe{
			ledRoot:   ledRoot,
			dtRoot:    dtRoot,
			inputRoot: inRoot,
			fileStat:  func(p string) bool { return p == clockProbe },
			clockOut: func(node, value string) error {
				written[node] = value
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()

		caps := st.Capabilities().Normalize()
		if !caps.Has(capability.FeatureDisplayText) || !caps.Topology.HasClock {
			t.Fatalf("YNDX-00020 must expose FeatureDisplayText and Topology.HasClock: %+v", caps)
		}
		if !st.Display().IsAvailable() {
			t.Fatal("expected Display().IsAvailable() true when mini2:white:clockA1 present")
		}
		if err := st.Display().SetText("12:34"); err != nil {
			t.Fatalf("SetText: %v", err)
		}
		if written["mini2:white:clockPLUS1"] != "255" {
			t.Fatalf("expected PLUS1=255, got %q", written["mini2:white:clockPLUS1"])
		}
		if err := st.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
		if st.ID() != device.ModelMini2 || st.Platform() != device.PlatformYandexMini2 {
			t.Fatalf("YNDX-00020 identity mismatch: %s / %s", st.ID(), st.Platform())
		}
	})

	t.Run("NewMini2 override and strict evdev capabilities", func(t *testing.T) {
		inRoot := t.TempDir()
		// Arbitrary unrelated devices must NEVER be guessed as Mini 2 touch/mute.
		writeMockFile(t, filepath.Join(inRoot, "event0", "device", "name"), "Power Button\n")
		writeMockFile(t, filepath.Join(inRoot, "event0", "device", "capabilities", "ev"), "3\n")
		writeMockFile(t, filepath.Join(inRoot, "event1", "device", "name"), "Random USB HID\n")
		writeMockFile(t, filepath.Join(inRoot, "event1", "device", "capabilities", "ev"), "100003\n")
		// Headphone jack gpio-keys without SW_MUTE_DEVICE (0x4 == bit 2) must be rejected.
		writeMockFile(t, filepath.Join(inRoot, "event2", "device", "name"), "gpio-keys\n")
		writeMockFile(t, filepath.Join(inRoot, "event2", "device", "capabilities", "ev"), "21\n")
		writeMockFile(t, filepath.Join(inRoot, "event2", "device", "capabilities", "sw"), "4\n")

		st, err := newStation(testOptions(), hwProbe{
			forceMini2: true,
			ledRoot:    t.TempDir(),
			dtRoot:     t.TempDir(),
			inputRoot:  inRoot,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()

		if st.ID() != device.ModelMini2 || st.Platform() != device.PlatformYandexMini2 {
			t.Fatalf("NewMini2 identity mismatch: %s / %s", st.ID(), st.Platform())
		}
		if st.multiIn == nil || st.multiIn.Count() != 0 {
			t.Fatalf("arbitrary unrelated input devices must not be selected; got count=%d", st.multiIn.Count())
		}

		// Add real Mini 2 switch device (SW_MUTE_DEVICE bit 14 = 0x4000) and CY8MBR31xx controller.
		inRoot2 := t.TempDir()
		writeMockFile(t, filepath.Join(inRoot2, "event0", "device", "name"), "gpio-keys\n")
		writeMockFile(t, filepath.Join(inRoot2, "event0", "device", "capabilities", "ev"), "21\n")
		writeMockFile(t, filepath.Join(inRoot2, "event0", "device", "capabilities", "sw"), "4\n")
		writeMockFile(t, filepath.Join(inRoot2, "event3", "device", "name"), "cy8cmbr3108\n")
		writeMockFile(t, filepath.Join(inRoot2, "event3", "device", "capabilities", "ev"), "3\n")
		writeMockFile(t, filepath.Join(inRoot2, "event3", "device", "capabilities", "key"), "40 0 0 0\n")
		writeMockFile(t, filepath.Join(inRoot2, "event4", "device", "name"), "gpio-keys\n")
		writeMockFile(t, filepath.Join(inRoot2, "event4", "device", "capabilities", "ev"), "23\n")
		writeMockFile(t, filepath.Join(inRoot2, "event4", "device", "capabilities", "sw"), "4000\n")

		in := newMini2Input(nil, inRoot2)
		if in.Count() != 2 {
			t.Fatalf("expected confirmed touch+mute devices, got %d", in.Count())
		}
		// Without readable /dev/input/event* nodes, initial state is unknown (not confirmed unmuted).
		in.Start(context.Background())
		in.Stop()
		if muted, known := in.MicMuteState(); muted || known {
			t.Fatalf("expected (false, false) on unreadable evdev, got muted=%v known=%v", muted, known)
		}
	})
}
