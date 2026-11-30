// Package generic implements the universal profile for desktop Linux,
// CI and emulators: software volume state, console LED logging and ALSA
// tools when available.
package generic

import (
	"context"
	"log"
	"sync"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// New builds the generic profile.
func New(opts platform.Options) (platform.Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	st := &station{
		lg:   opts.Logger,
		caps: common.Caps(device.ModelGeneric),
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice: "default",
		CaptureDevice:  "default",
		DefaultRate:    48000,
		DefaultCh:      2,
		Chime:          audio.ChimeActivation,
		SoftwareMixer:  true, // amixer is usually absent on desktop hosts
	}, opts.Logger)
	st.led = &consoleLED{lg: opts.Logger}
	st.input = common.NewConfirmedNoSwitchInput()
	return st, nil
}

// station is the universal profile for non-station hosts.
type station struct {
	lg    *log.Logger
	caps  capability.Device
	audio *alsa.Audio
	led   *consoleLED
	input *common.InertInput
}

func (s *station) ID() string                      { return device.ModelGeneric }
func (s *station) Platform() string                { return device.PlatformGeneric }
func (s *station) Name() string                    { return "Generic Linux host / emulator" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return common.NoDisplay{} }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[generic-station] initialized generic audio and indicator drivers")
	return nil
}

func (s *station) Close() error {
	_ = s.audio.StopPlayback()
	return nil
}

// consoleLED is software-only LED state: it logs every operation
// instead of touching hardware.
type consoleLED struct {
	lg *log.Logger

	mu    sync.Mutex
	color led.Color
}

func (l *consoleLED) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	l.color = led.Color{r, g, b}
	l.mu.Unlock()
	l.lg.Printf("[generic-indicator] RGB set -> (%d, %d, %d)", r, g, b)
	return nil
}

func (l *consoleLED) SetState(state led.NamedState) error {
	c, _ := led.StateColor(state)
	return l.SetRGB(c[0], c[1], c[2])
}

func (l *consoleLED) PlayPattern(string) error {
	return hal.ErrUnsupported
}

func (l *consoleLED) Stop() error {
	return l.SetRGB(0, 0, 0)
}

func (l *consoleLED) RGBAvailable() bool     { return true }
func (l *consoleLED) PatternAvailable() bool { return false }

// GetColor returns the last color written (test helper).
func (l *consoleLED) GetColor() led.Color {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.color
}
