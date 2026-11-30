// Package yass is the Yandex Station SDK: a Go SDK for building apps,
// services and extensions that use the hardware of Yandex Station smart
// speakers.
//
// The SDK offers three integration styles:
//
//  1. In-process library use: open the device HAL directly with Open
//     (hardware detection) or OpenMock (no hardware) and call the hal
//     interfaces.
//  2. The yassd daemon: run cmd/yassd and talk to it over the local IPC
//     socket from any language (see yass/pkg/ipc and docs/PLUGIN_API.md).
//  3. In-process plugins: implement plugin.Plugin and register it with a
//     plugin.Manager.
//
// YASS is an independent community project. It is not an official Yandex
// SDK and is not affiliated with or endorsed by Yandex.
package yass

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
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"
	"github.com/OpenYAS/yass/pkg/ipc"
	"github.com/OpenYAS/yass/pkg/plugin"
	"github.com/OpenYAS/yass/pkg/version"
)

// Version is the SDK version.
const Version = version.SDK

// BuildVersionInfo returns structured version metadata for the SDK, capability
// contract, and IPC protocol.
func BuildVersionInfo() version.Info { return version.Current() }

// Options configures Open.
type Options struct {
	// Mock opens the built-in mock HAL instead of real hardware.
	Mock bool
	// Model forces an explicit model ID (e.g. "station-lite") instead
	// of hardware detection.
	Model string
	// Logger receives driver diagnostics.
	Logger *log.Logger
	// LiteVolumeStatePath overrides the Station Lite vendor volume state file.
	LiteVolumeStatePath string
	// LiteMuteStatePath overrides the Station Lite persisted speaker mute state file.
	LiteMuteStatePath string
}

// Instance is an opened device: hardware HAL, capability descriptor,
// event bus and input hub.
type Instance struct {
	hal       *platform.StationHAL
	st        platform.Station
	caps      capability.Device
	bus       *events.Bus
	hub       *input.Hub
	bridge    *eventbridge.Bridge
	closeOnce sync.Once
	closeErr  error
}

// OpenContext detects the current hardware, initializes the matching driver
// bound to ctx and returns the device instance. If ctx is canceled during hardware
// probe or initialization, partially acquired resources are released and ctx.Err()
// is returned.
func OpenContext(ctx context.Context, opts Options) (*Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.Mock {
		return OpenMockContext(ctx, opts)
	}
	reg := platform.NewRegistry()
	drivers.RegisterAll(reg)
	st, err := reg.Detect(platform.Options{
		Logger:              opts.Logger,
		LiteVolumeStatePath: opts.LiteVolumeStatePath,
		LiteMuteStatePath:   opts.LiteMuteStatePath,
	}, opts.Model)
	if err != nil {
		return nil, err
	}
	return newInstanceContext(ctx, st, opts.Logger)
}

// Open detects the current hardware, initializes the matching driver and
// returns the device instance. Use Options.Model to override detection
// and Options.Mock to open the built-in mock device instead.
func Open(opts Options) (*Instance, error) {
	return OpenContext(context.Background(), opts)
}

// OpenMockContext returns an instance backed by the in-memory mock HAL bound to ctx.
func OpenMockContext(ctx context.Context, opts Options) (*Instance, error) {
	return newInstanceContext(ctx, platform.NewMockStation(), opts.Logger)
}

// OpenMock returns an instance backed by the in-memory mock HAL. It is
// intended for development, tests and examples without hardware.
func OpenMock(opts Options) (*Instance, error) {
	return OpenMockContext(context.Background(), opts)
}

// newInstanceContext initializes the station and wires the facade.
func newInstanceContext(ctx context.Context, st platform.Station, lg *log.Logger) (*Instance, error) {
	if lg == nil {
		lg = log.Default()
	}
	if err := ctx.Err(); err != nil {
		_ = st.Close()
		return nil, err
	}
	if err := st.Init(ctx); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("init %s: %w", st.ID(), err)
	}
	if err := ctx.Err(); err != nil {
		_ = st.Close()
		return nil, err
	}
	i := &Instance{
		hal:  platform.NewHAL(st, lg),
		st:   st,
		caps: st.Capabilities().Normalize(),
		bus:  events.NewBus(ctx),
		hub:  input.NewHub(ctx, st.Input()),
	}
	var err error
	i.bridge, err = eventbridge.Start(ctx, i.hub, i.bus, st.ID(), lg)
	if err != nil {
		lg.Printf("[yass] input event forwarding unavailable: %v", err)
	}
	if err := ctx.Err(); err != nil {
		_ = i.Close()
		return nil, err
	}
	return i, nil
}

// HAL returns the model-independent hardware facade owned by this Instance.
// The returned subsystems remain valid until Close() is called; after Close(),
// operations return hal.ErrUnavailable. Calls on individual controllers are safe
// for concurrent use according to pkg/hal contracts.
func (i *Instance) HAL() hal.StationHAL { return i.hal }

// Capabilities returns the normalized, verified capability descriptor.
// Unknown or unverified features are never inferred.
func (i *Instance) Capabilities() capability.Device { return i.caps }

// Has reports whether a capability feature is verified and available.
func (i *Instance) Has(feature string) bool { return i.caps.Has(feature) }

// Events returns the in-process broadcast event bus (button presses, lifecycle).
// The bus closes automatically when Close() completes.
func (i *Instance) Events() *events.Bus { return i.bus }

// InputHub returns the fan-out hub over hardware input events. Callers should
// subscribe via InputHub rather than reading raw evdev nodes directly.
func (i *Instance) InputHub() *input.Hub { return i.hub }

// Plugins returns a manager bound to this instance's HAL and bus.
func (i *Instance) Plugins(logger *log.Logger) *plugin.Manager {
	return plugin.NewManager(i.hal, i.caps, i.bus, logger)
}

// Gateway builds an IPC gateway bound to this instance, for embedding a
// local HTTP/UNIX API into custom daemons without OpenQuasar.
func (i *Instance) Gateway(socketPath, masterToken string) (*ipc.Gateway, error) {
	g, err := ipc.NewGateway(i.hal, i.caps, ipc.Options{
		SocketPath:  socketPath,
		MasterToken: masterToken,
	})
	if err != nil {
		return nil, err
	}
	g.AttachBus(i.bus)
	return g, nil
}

// Close stops event forwarding, closes subsystems and releases hardware handles.
// It is idempotent and safe to call multiple times.
func (i *Instance) Close() error {
	i.closeOnce.Do(func() {
		if i.bridge != nil {
			i.bridge.Close()
		}
		i.closeErr = errors.Join(i.hub.Close(), i.bus.Close(), i.hal.Close(), i.st.Close())
	})
	return i.closeErr
}
