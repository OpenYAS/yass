package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"github.com/OpenYAS/yass/internal/eventbridge"

	"github.com/OpenYAS/yass/internal/drivers"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/input"
	"github.com/OpenYAS/yass/pkg/ipc"
	"github.com/OpenYAS/yass/pkg/plugin"
)

// Options configures a Daemon.
type Options struct {
	// Mock forces the built-in mock HAL instead of hardware detection.
	Mock bool
	// Model overrides hardware detection with an explicit model ID
	// (e.g. "station-lite"). Ignored in mock mode.
	Model string
	// SocketPath is the IPC socket path (required).
	SocketPath string
	// MasterToken is the full-permission API token (required).
	MasterToken string
	// Logger receives daemon logs.
	Logger *log.Logger
}

func (o Options) logger() *log.Logger {
	if o.Logger == nil {
		return log.Default()
	}
	return o.Logger
}

// Daemon owns the complete runtime: hardware driver, HAL, event bus,
// input hub, plugin manager, IPC gateway and the application supervisor.
type Daemon struct {
	opts       Options
	lg         *log.Logger
	station    platform.Station
	hal        *platform.StationHAL
	caps       capability.Device
	bus        *events.Bus
	hub        *input.Hub
	gateway    *ipc.Gateway
	plugins    *plugin.Manager
	supervisor *Supervisor
	bridge     *eventbridge.Bridge
	cancel     context.CancelFunc
	closeOnce  sync.Once
	closeErr   error
}

// New detects the hardware (or builds the mock), wires every subsystem
// and prepares the IPC gateway. Call Start to serve, Close to release.
func New(opts Options) (*Daemon, error) {
	if opts.SocketPath == "" {
		return nil, errors.New("socket path is required")
	}
	if opts.MasterToken == "" {
		return nil, errors.New("master token is required")
	}
	lg := opts.logger()
	var st platform.Station
	var err error
	if opts.Mock {
		st = platform.NewMockStation()
	} else {
		reg := platform.NewRegistry()
		drivers.RegisterAll(reg)
		st, err = reg.Detect(platform.Options{Logger: lg}, opts.Model)
	}
	if err != nil {
		return nil, err
	}
	return newWithStation(opts, st)
}

// newWithStation is the injected-station seam for hardware-free lifecycle
// tests. Construction may select a station, but cannot initialize or close it
// until the socket namespace has been acquired successfully.
func newWithStation(opts Options, st platform.Station) (*Daemon, error) {
	r, err := ipc.ReserveSocket(ipc.Options{
		SocketPath: opts.SocketPath, MasterToken: opts.MasterToken, Logger: opts.logger(),
	})
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if st == nil {
		return nil, errors.New("station is required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := st.Init(ctx); err != nil {
		cancel()
		_ = st.Close()
		return nil, fmt.Errorf("init %s: %w", st.ID(), err)
	}
	d := &Daemon{opts: opts, lg: opts.logger(), station: st, cancel: cancel}
	ok := false
	defer func() {
		if !ok {
			_ = d.Close()
		}
	}()
	d.hal = platform.NewHAL(st, d.lg)
	d.caps = st.Capabilities().Normalize()
	d.bus = events.NewBus(ctx)
	d.hub = input.NewHub(ctx, st.Input())
	d.bridge, err = eventbridge.Start(ctx, d.hub, d.bus, st.ID(), d.lg)
	if err != nil {
		d.lg.Printf("[yass] input event forwarding unavailable: %v", err)
	}
	d.plugins = plugin.NewManager(d.hal, d.caps, d.bus, d.lg)
	d.gateway, err = r.Gateway(d.hal, d.caps)
	if err != nil {
		return nil, err
	}
	d.gateway.AttachBus(d.bus)
	d.supervisor, err = NewSupervisor(ctx, d.gateway, d.bus, d.lg)
	if err != nil {
		return nil, err
	}
	ok = true
	return d, nil
}

// Start begins serving the socket acquired by New, after all wiring is ready.
func (d *Daemon) Start() error {
	return d.gateway.Start()
}

// Plugins exposes the plugin manager for registration before Start.
func (d *Daemon) Plugins() *plugin.Manager { return d.plugins }

// Supervisor exposes the app supervisor for manifest registration.
func (d *Daemon) Supervisor() *Supervisor { return d.supervisor }

// Gateway exposes the IPC gateway (extra routes, tokens).
func (d *Daemon) Gateway() *ipc.Gateway { return d.gateway }

// Capabilities returns the device capability descriptor.
func (d *Daemon) Capabilities() capability.Device { return d.caps }

// Events returns the daemon event bus.
func (d *Daemon) Events() *events.Bus { return d.bus }

// Station returns the underlying model driver (advanced use).
func (d *Daemon) Station() platform.Station { return d.station }

// Close stops the supervisor and plugins, shuts the gateway down, closes
// the hub and bus and releases the hardware.
func (d *Daemon) Close() error {
	d.closeOnce.Do(func() {
		d.cancel()
		if d.gateway != nil {
			d.closeErr = errors.Join(d.closeErr, d.gateway.Close(context.Background()))
		}
		if d.supervisor != nil {
			d.supervisor.StopAll()
		}
		if d.plugins != nil {
			_ = d.plugins.Stop() // Stop also reports the normal not-started phase.
			d.plugins.Close()
		}
		if d.bridge != nil {
			d.bridge.Close()
		}
		if d.hub != nil {
			d.closeErr = errors.Join(d.closeErr, d.hub.Close())
		}
		if d.bus != nil {
			d.closeErr = errors.Join(d.closeErr, d.bus.Close())
		}
		if d.hal != nil {
			d.closeErr = errors.Join(d.closeErr, d.hal.Close())
		}
		d.closeErr = errors.Join(d.closeErr, d.station.Close())
	})
	return d.closeErr
}
