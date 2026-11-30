package platform

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
	"github.com/OpenYAS/yass/pkg/system"
)

// NewHAL wraps a model driver into the public hal.StationHAL: it layers
// data-driven .led animations over the driver's low-level LED subsystem
// and wires live system metrics. Audio, input and display subsystems are
// forwarded unchanged.
func NewHAL(st Station, lg *log.Logger) *StationHAL {
	if lg == nil {
		lg = log.Default()
	}
	return &StationHAL{
		st:      st,
		ledCtrl: newLEDController(st.LED()),
		sysCtrl: &systemController{st: st},
	}
}

// StationHAL is the public hardware facade over one model driver. It
// implements hal.StationHAL.
type StationHAL struct {
	st      Station
	ledCtrl hal.LedController
	sysCtrl *systemController

	mu     sync.Mutex
	closed bool
}

func (h *StationHAL) ID() string                     { return h.st.ID() }
func (h *StationHAL) Platform() string               { return h.st.Platform() }
func (h *StationHAL) Name() string                   { return h.st.Name() }
func (h *StationHAL) Audio() hal.AudioController     { return h.st.Audio() }
func (h *StationHAL) Input() hal.InputController     { return h.st.Input() }
func (h *StationHAL) Display() hal.DisplayController { return h.st.Display() }
func (h *StationHAL) LED() hal.LedController         { return h.ledCtrl }
func (h *StationHAL) System() hal.SystemController   { return h.sysCtrl }

// Capabilities returns the driver's verified capability descriptor.
func (h *StationHAL) Capabilities() capability.Device {
	return h.st.Capabilities()
}

// Close stops HAL workers (active LED animations). It does not close the
// underlying Station; the owner calls Station.Close separately.
func (h *StationHAL) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	_ = h.ledCtrl.Stop()
	return nil
}

// ledController implements hal.LedController over a driver LEDSubsystem,
// adding .led data-driven animations with replacement semantics.
type ledController struct {
	mu  sync.Mutex
	sub LEDSubsystem
	ani *led.Animator
}

func newLEDController(sub LEDSubsystem) hal.LedController {
	base := &ledController{
		sub: sub,
		ani: led.NewAnimator(subTarget{sub: sub}, led.Color{0, 0, 0}),
	}
	if addr, ok := sub.(AddressableLEDSubsystem); ok {
		return &addressableLEDController{
			ledController: base,
			addrSub:       addr,
		}
	}
	return base
}

type addressableLEDController struct {
	*ledController
	addrSub AddressableLEDSubsystem
}

func (a *addressableLEDController) LEDCount() int {
	return a.addrSub.LEDCount()
}

func (a *addressableLEDController) SetPixelRGB(index int, r, g, b uint8) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.ani.Stop()
	return a.addrSub.SetPixelRGB(index, r, g, b)
}

func (a *addressableLEDController) SetAllRGB(colors [][3]uint8) error {
	count := a.LEDCount()
	if len(colors) != count {
		return fmt.Errorf("SetAllRGB: expected %d colors, got %d", count, len(colors))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.ani.Stop()
	return a.addrSub.SetAllRGB(colors)
}

type subTarget struct {
	sub LEDSubsystem
}

func (t subTarget) SetRGB(r, g, b uint8) error {
	return t.sub.SetRGB(r, g, b)
}

func (t subTarget) SetAllRGB(colors [][3]uint8) error {
	if a, ok := t.sub.(AddressableLEDSubsystem); ok {
		return a.SetAllRGB(colors)
	}
	if len(colors) > 0 {
		return t.sub.SetRGB(colors[0][0], colors[0][1], colors[0][2])
	}
	return nil
}

func (l *ledController) RGBAvailable() bool     { return l.sub.RGBAvailable() }
func (l *ledController) PatternAvailable() bool { return l.sub.PatternAvailable() }

func (l *ledController) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	// A direct color write replaces any running animation.
	_ = l.ani.Stop()
	return l.sub.SetRGB(r, g, b)
}

func (l *ledController) SetState(state string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.ani.Stop()
	return l.sub.SetState(led.ParseState(state))
}

// PlayPattern starts a named firmware pattern, if the model provides one.
func (l *ledController) PlayPattern(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ani.PlayNamed(name, l.sub.PlayPattern)
}

// PlayPatternData parses data as a .led animation and plays it until ctx
// is done. Starting another animation replaces it.
func (l *ledController) PlayPatternData(ctx context.Context, data string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ani.PlayData(ctx, data)
}

func (l *ledController) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.ani.Stop()
	return l.sub.Stop()
}

// systemController implements hal.SystemController from the driver's
// identity plus live /proc metrics.
type systemController struct {
	st Station
}

func (s *systemController) Info() hal.SystemInfo {
	caps := s.st.Capabilities()
	return hal.SystemInfo{
		ID:       s.st.ID(),
		Platform: s.st.Platform(),
		Name:     s.st.Name(),
		Model:    caps.Model,
		Features: caps.Features,
	}
}

func (s *systemController) Stats() (hal.SystemStats, error) {
	if controller := s.st.System(); controller != nil {
		return controller.Stats()
	}
	return system.ReadStats(), nil
}
