// Package platform defines the driver-side contracts between YASS and
// model-specific station drivers, plus the registry and hardware
// detection used by the daemon and the library facade.
//
// Applications never import this package: they consume the public
// hal.StationHAL interface. The Station contract here is an internal
// integration layer for bundled drivers.
package platform

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// Station is one model-specific hardware profile.
type Station interface {
	ID() string
	Platform() string
	Name() string
	// Capabilities reports what this driver actually implements on this
	// model. It must never claim unimplemented features.
	Capabilities() capability.Device
	Audio() hal.AudioController
	LED() LEDSubsystem
	Input() hal.InputController
	Display() hal.DisplayController
	System() hal.SystemController
	// Init prepares hardware (mixer setup, listeners). It must be
	// side-effect free on unsupported hardware: failing probes are logged
	// and skipped, not fatal.
	Init(ctx context.Context) error
	// Close releases hardware resources and stops background workers.
	Close() error
}

// LEDSubsystem is the low-level LED surface a driver implements. The
// runtime layers data-driven .led animations on top of it.
type LEDSubsystem interface {
	SetRGB(r, g, b uint8) error
	SetState(state led.NamedState) error
	// PlayPattern starts a named firmware pattern managed by the driver.
	PlayPattern(name string) error
	Stop() error
	RGBAvailable() bool
	PatternAvailable() bool
}

// AddressableLEDSubsystem extends LEDSubsystem for drivers supporting
// per-LED indexed color writes.
type AddressableLEDSubsystem interface {
	LEDSubsystem
	LEDCount() int
	SetPixelRGB(index int, r, g, b uint8) error
	SetAllRGB(colors [][3]uint8) error
}

// Options carries driver construction parameters.
type Options struct {
	Logger              *log.Logger
	LiteVolumeStatePath string
	LiteMuteStatePath   string
}

// Factory builds a Station instance.
type Factory func(opts Options) (Station, error)

// Registry maps model IDs to driver factories.
type Registry struct {
	mu    sync.RWMutex
	byID  map[string]Factory
	known []string
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{byID: make(map[string]Factory)}
}

// Register adds a factory under a model ID (case-insensitive). The last
// registration for an ID wins.
func (r *Registry) Register(id string, f Factory) {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" || f == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[id]; !ok {
		r.known = append(r.known, id)
	}
	r.byID[id] = f
}

// Get returns the factory for a model ID.
func (r *Registry) Get(id string) (Factory, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, ok := r.byID[strings.ToLower(strings.TrimSpace(id))]
	return f, ok
}

// ModelIDs lists registered IDs in registration order.
func (r *Registry) ModelIDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.known...)
}

// Detection probe locations. Variables so tests can redirect them.
var (
	DeviceTreeCompatiblePath = "/proc/device-tree/compatible"
	DeviceTreeModelPath      = "/proc/device-tree/model"
	ASoundCardsPath          = "/proc/asound/cards"
	SysfsLEDsRoot            = "/sys/class/leds"
	// A hook also lets non-Linux tests model sysfs names containing colons.
	ledNodeExists = func(node string) bool {
		_, err := os.Stat(filepath.Join(SysfsLEDsRoot, node, "brightness"))
		return err == nil
	}
)

// sysfsProbe maps a distinctive sysfs LED node prefix to a model ID.
var sysfsProbe = []struct {
	node string
	id   string
}{
	{"micro:red:ring1", device.ModelLite},
	{"plum:red:ring1", device.ModelLite2},
	{"orion:red:ring0", device.ModelOrion},
	{"mini2:white:clockA1", device.ModelMini2},
	{"mini2:red:ring1", device.ModelMini2},
	{"cucumber:red:ring0", device.ModelMidi},
}

// Detect chooses and builds the Station for the current host. Probe
// order: explicit override, device-tree model, sysfs LED nodes, ALSA
// cards, then the generic profile. Recognized unsupported model evidence
// stops detection rather than selecting an older profile. All probes are
// read-only; construction does not call Station.Init.
func (r *Registry) Detect(opts Options, override string) (Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}

	targetID := strings.ToLower(strings.TrimSpace(override))
	if targetID != "" {
		f, ok := r.Get(targetID)
		if !ok {
			return nil, fmt.Errorf("unknown station model %q (registered: %v)", targetID, r.ModelIDs())
		}
		opts.Logger.Printf("[yass] using explicit station profile: %s", targetID)
		return f(opts)
	}

	// 1. Device tree compatible string (more specific than model; e.g. yandex,station-midi
	// identifies Station 2/yandexmidi while model says "Yandex Station Midi"), then model.
	if st, done, err := r.detectFromProbe(opts, DeviceTreeCompatiblePath, "device-tree compatible"); done {
		return st, err
	}
	if st, done, err := r.detectFromProbe(opts, DeviceTreeModelPath, "device-tree model"); done {
		return st, err
	}

	// 2. Model-specific sysfs LED nodes (Lite/Lite2/Mini/Midi/Station3).
	for _, p := range sysfsProbe {
		if ledNodeExists(p.node) {
			opts.Logger.Printf("[yass] detected sysfs LED node %q -> %s", p.node, p.id)
			if f, ok := r.Get(p.id); ok {
				return f(opts)
			}
		}
	}

	// 3. ALSA sound card names.
	if st, done, err := r.detectFromProbe(opts, ASoundCardsPath, "ALSA card names"); done {
		return st, err
	}

	// 4. Generic host (desktop, CI, emulator).
	opts.Logger.Printf("[yass] falling back to generic platform profile")
	if f, ok := r.Get(device.ModelGeneric); ok {
		return f(opts)
	}
	return nil, errors.New("no suitable platform profile registered")
}

func (r *Registry) detectFromProbe(opts Options, path, source string) (Station, bool, error) {
	val, ok := readTrimmed(path)
	if !ok {
		return nil, false, nil
	}
	opts.Logger.Printf("[yass] %s: %q", source, val)
	if device.IsUnsupported(val) {
		return nil, true, fmt.Errorf("unsupported station model in %s: %q (use an explicit profile only after verifying hardware compatibility)", source, val)
	}
	if id := device.Identify(val); id != device.ModelUnknown {
		if f, ok := r.Get(id); ok {
			st, err := f(opts)
			return st, true, err
		}
		return nil, true, fmt.Errorf("detected station model %q has no registered driver", id)
	}
	return nil, false, nil
}

func readTrimmed(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	s := strings.TrimSpace(string(b))
	return s, s != ""
}
