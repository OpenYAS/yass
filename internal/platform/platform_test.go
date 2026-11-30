package platform

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenYAS/yass/pkg/device"
)

// probeStation makes Init a test failure: detection must only construct a
// driver, never open hardware, start listeners or execute mixer commands.
type probeStation struct {
	Station
	id string
	t  *testing.T
}

func (s *probeStation) ID() string { return s.id }
func (s *probeStation) Init(context.Context) error {
	s.t.Fatal("Detect called Init")
	return nil
}

func probeRegistry(t *testing.T) (*Registry, *int) {
	t.Helper()
	root := t.TempDir()
	oldCompat, oldDT, oldCards, oldLEDs := DeviceTreeCompatiblePath, DeviceTreeModelPath, ASoundCardsPath, SysfsLEDsRoot
	oldExists := ledNodeExists
	ledNodeExists = func(string) bool { return false }
	DeviceTreeCompatiblePath = filepath.Join(root, "compatible")
	DeviceTreeModelPath = filepath.Join(root, "model")
	ASoundCardsPath = filepath.Join(root, "cards")
	SysfsLEDsRoot = filepath.Join(root, "leds")
	t.Cleanup(func() {
		DeviceTreeCompatiblePath, DeviceTreeModelPath, ASoundCardsPath, SysfsLEDsRoot = oldCompat, oldDT, oldCards, oldLEDs
		ledNodeExists = oldExists
	})
	r, calls := NewRegistry(), new(int)
	for _, id := range device.ModelIDs() {
		id := id
		r.Register(id, func(Options) (Station, error) {
			*calls++
			return &probeStation{id: id, t: t}, nil
		})
	}
	return r, calls
}

func writeProbe(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDetectSyntheticProbes(t *testing.T) {
	cases := []struct {
		name, compat, dt, node, cards, override, want string
	}{
		{name: "empty host", want: device.ModelGeneric},
		{name: "shared Amlogic card", cards: "0 [AML-AUGESOUND]: AML-AUGESOUND", want: device.ModelGeneric},
		{name: "unknown DT uses distinctive sysfs", dt: "Amlogic board", node: "plum:red:ring1", cards: "audiocodec", want: device.ModelLite2},
		{name: "specific Lite2", dt: "Yandex Station Lite 2\x00", node: "micro:red:ring1", want: device.ModelLite2},
		{name: "specific Mini3", dt: "Yandex Station Mini 3", cards: "rk3308", want: device.ModelMini3},
		{name: "Max board", dt: "yandexstation_2", node: "micro:red:ring1", want: device.ModelMax},
		{name: "Midi board", dt: "cucumber", want: device.ModelMidi},
		{name: "Station 2 compatible beats Yandex Station Midi model", compat: "yandex,station-midi\x00amlogic,axg\x00", dt: "Yandex Station Midi", want: device.ModelStation2},
		{name: "Station 2 explicit DT", dt: "yandexmidi", want: device.ModelStation2},
		{name: "Mini3Pro board", dt: "pickle", want: device.ModelMini3Pro},
		{name: "Orion LED", node: "orion:red:ring0", want: device.ModelOrion},
		{name: "legacy Mini card", cards: "audiocodec", want: device.ModelMini},
		{name: "explicit override wins", dt: "pickle", override: device.ModelGeneric, want: device.ModelGeneric},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, calls := probeRegistry(t)
			if tc.compat != "" {
				writeProbe(t, DeviceTreeCompatiblePath, tc.compat)
			}
			if tc.dt != "" {
				writeProbe(t, DeviceTreeModelPath, tc.dt)
			}
			if tc.node != "" {
				ledNodeExists = func(node string) bool { return node == tc.node }
			}
			if tc.cards != "" {
				writeProbe(t, ASoundCardsPath, tc.cards)
			}
			st, err := r.Detect(Options{Logger: log.New(io.Discard, "", 0)}, tc.override)
			if err != nil {
				t.Fatal(err)
			}
			if st.ID() != tc.want || *calls != 1 {
				t.Fatalf("got %s (%d factory calls), want %s (1 call)", st.ID(), *calls, tc.want)
			}
		})
	}
}

func TestUnsupportedDeviceTreeStopsWeakerProbes(t *testing.T) {
	for _, dt := range []string{
		"yandexstation", "Station 1", "chiron", "duo-max", "pickle2",
		"Yandex Station Mini 3 Pro Ultra", "Station 2 Pro", "Station Mini 4", "Station Lite 3",
		"yandexstation_3", "Station Max 2", "Station 4",
	} {
		t.Run(dt, func(t *testing.T) {
			r, calls := probeRegistry(t)
			writeProbe(t, DeviceTreeModelPath, dt)
			// Even a stale Lite LED node and two legacy ALSA hints must
			// not override explicit unsupported device-tree identity.
			ledNodeExists = func(node string) bool { return node == "micro:red:ring1" }
			writeProbe(t, ASoundCardsPath, "AML-AUGESOUND audiocodec")
			st, err := r.Detect(Options{}, "")
			if err == nil || st != nil || *calls != 0 {
				t.Fatalf("unsupported DT selected a factory: station=%v err=%v calls=%d", st, err, *calls)
			}
		})
	}
}

func TestDetectRegistryFailures(t *testing.T) {
	r, calls := probeRegistry(t)
	if _, err := r.Detect(Options{}, "no-such-model"); err == nil || *calls != 0 {
		t.Fatal("unknown override must fail without calling a factory")
	}
	wantErr := errors.New("factory failed")
	r.Register("broken", func(Options) (Station, error) { return nil, wantErr })
	if _, err := r.Detect(Options{}, "broken"); !errors.Is(err, wantErr) {
		t.Fatalf("factory error lost: %v", err)
	}
	writeProbe(t, DeviceTreeModelPath, "cucumber")
	if _, err := NewRegistry().Detect(Options{}, ""); err == nil {
		t.Fatal("recognized model without registered driver must not fall through")
	}
}
