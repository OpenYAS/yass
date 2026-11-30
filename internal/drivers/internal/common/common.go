// Package common holds driver-support plumbing shared by the model
// packages: capability lookup, system controller, firmware pattern
// player and honest stubs for unsupported subsystems.
package common

import (
	"context"
	"regexp"
	"sync"

	"github.com/OpenYAS/yass/internal/process"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
	"github.com/OpenYAS/yass/pkg/system"
)

// Caps returns the normalized capability descriptor of a known model
// profile.
func Caps(id string) capability.Device {
	p, ok := device.ProfileByID(id)
	if !ok {
		return capability.Device{Model: id}.Normalize()
	}
	return p.Capabilities.Normalize()
}

// System implements hal.SystemController for bundled drivers: identity
// from the driver plus live metrics from pkg/system.
type System struct {
	caps     capability.Device
	id       string
	platform string
	name     string
}

// NewSystem builds a System controller for one driver.
func NewSystem(caps capability.Device, id, platform, name string) *System {
	return &System{caps: caps, id: id, platform: platform, name: name}
}

func (s *System) Info() hal.SystemInfo {
	return hal.SystemInfo{
		ID:       s.id,
		Platform: s.platform,
		Name:     s.name,
		Model:    s.caps.Model,
		Features: s.caps.Features,
	}
}

func (s *System) Stats() (hal.SystemStats, error) {
	return system.ReadStats(), nil
}

// ValidPatternName matches firmware LED pattern file names.
var ValidPatternName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// PatternPlayer runs a firmware LED player binary for one pattern at a
// time. Start replaces any running pattern; Stop terminates it.
type PatternPlayer struct {
	proc process.OwnedProcess
}

// NewPatternPlayer creates an idle pattern player.
func NewPatternPlayer() *PatternPlayer {
	return &PatternPlayer{}
}

// Start launches the pattern player binary with one .led file.
func (p *PatternPlayer) Start(binary, patternFile string) error {
	return p.proc.Start(context.Background(), process.Spec{
		Name: binary,
		Args: []string{patternFile},
	})
}

// Stop terminates the running pattern player, if any.
func (p *PatternPlayer) Stop() error {
	return p.proc.Stop()
}

// RGBFunc adapts a raw color-write function to the led.Target contract
// (used by led.SetState in model drivers).
type RGBFunc func(r, g, b uint8) error

// SetRGB implements led.Target.
func (f RGBFunc) SetRGB(r, g, b uint8) error { return f(r, g, b) }

// NoDisplay is the display subsystem of models without a usable
// display: every operation reports hal.ErrUnsupported.
type NoDisplay struct{}

func (NoDisplay) SetText(string) error { return hal.ErrUnsupported }
func (NoDisplay) Clear() error         { return hal.ErrUnsupported }
func (NoDisplay) IsAvailable() bool    { return false }
func (NoDisplay) DisplayInfo() hal.DisplayInfo {
	return hal.DisplayInfo{Available: false, Kind: "none"}
}

// NoLED is the LED subsystem of models whose LED hardware is not
// reverse-engineered yet: every operation reports hal.ErrUnsupported.
type NoLED struct{}

func (NoLED) SetRGB(uint8, uint8, uint8) error { return hal.ErrUnsupported }
func (NoLED) SetState(led.NamedState) error    { return hal.ErrUnsupported }
func (NoLED) PlayPattern(string) error         { return hal.ErrUnsupported }
func (NoLED) Stop() error                      { return hal.ErrUnsupported }
func (NoLED) RGBAvailable() bool               { return false }
func (NoLED) PatternAvailable() bool           { return false }

// InertInput is the input subsystem of models whose button matrix is
// not reverse-engineered yet: the event channel is closed immediately
// and the mic mute state remains unknown unless micSwitchConfirmedAbsent
// is explicitly set for hardware known to lack a physical mute switch.
type InertInput struct {
	events                   chan hal.InputEvent
	once                     sync.Once
	micSwitchConfirmedAbsent bool
}

// NewInertInput creates an inert input subsystem with unknown mic mute state.
func NewInertInput() *InertInput {
	return &InertInput{events: make(chan hal.InputEvent)}
}

// NewConfirmedNoSwitchInput creates an inert input subsystem that explicitly
// reports no hardware microphone mute switch is present on the host.
func NewConfirmedNoSwitchInput() *InertInput {
	return &InertInput{
		events:                   make(chan hal.InputEvent),
		micSwitchConfirmedAbsent: true,
	}
}

func (i *InertInput) Events() <-chan hal.InputEvent {
	i.once.Do(func() { close(i.events) })
	return i.events
}

func (i *InertInput) IsMicMuted() bool { return false }

// InputState reports whether the absence of a mute switch is confirmed.
func (i *InertInput) InputState() hal.InputState {
	return hal.InputState{
		MicSwitchConfirmedAbsent: i.micSwitchConfirmedAbsent,
	}
}
