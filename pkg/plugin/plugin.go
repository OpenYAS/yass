// Package plugin hosts trusted in-process Go extensions.
//
// Plugins are registered explicitly with a Manager, initialized in a
// deterministic order, and started with rollback: if a plugin fails to
// start, the already started ones are stopped in reverse order.
//
// Plugins run inside the host process with the full capabilities of that
// process. External applications can use separate processes and the IPC
// socket, but this alone is not a security sandbox: applications inherit
// the host user's OS permissions (see docs/SECURITY.md).
package plugin

import (
	"context"
	"log"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

// EventHandler receives an event type and its payload.
type EventHandler func(eventType string, data any)

// Environment is the runtime context handed to a plugin at Init.
type Environment interface {
	// HAL exposes the device hardware. Always check hal.ErrUnsupported
	// and capability availability instead of assuming a model.
	HAL() hal.StationHAL
	// Capabilities reports the verified features of the current device.
	Capabilities() capability.Device
	// Logger returns the host logger.
	Logger() *log.Logger
	// EmitEvent publishes an event on the host bus with this plugin as
	// the source.
	EmitEvent(eventType string, data any)
	// SubscribeEvents registers a handler for bus events and returns an
	// idempotent unsubscribe function.
	SubscribeEvents(handler EventHandler) (unsubscribe func())
}

// Plugin is the contract for in-process Go extensions.
type Plugin interface {
	ID() string
	// Init wires the plugin to the environment; do not acquire long-lived
	// resources here. Called once, in registration order.
	Init(ctx context.Context, env Environment) error
	// Start activates the plugin. Called once after all plugins are
	// initialized, in registration order.
	Start(ctx context.Context) error
	// Stop releases resources. Called in reverse registration order.
	Stop() error
}

// Info describes a registered plugin.
type Info struct {
	ID     string `json:"id"`
	Active bool   `json:"active"`
}
