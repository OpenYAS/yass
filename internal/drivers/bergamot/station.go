// Package bergamot implements the Yandex Station Mini 3 driver.
//
// Facts verified by the community on live firmware 0.369.1.50
// (reverse-mini-3.md, YSE msg 97442/97703/97812/81944):
//   - Touch panel: aw933xx (/dev/input/event1), EV_KEY 114/115/582 (582=Action), shared non-grab.
//   - Audio: ALSA default (dmix -> hw:0,0 @ 48 kHz), Master mixer (ACM8625 via hardvold).
//   - LED ring: /dev/fb0 ("logo", 6x1 BGR888, 18-byte frames); ledfb-logo sysfs mirrors fb0.
//   - Clock display: 32 sysfs nodes bergamot:white:clock{A..G}{0..3} + clock{DH,DL,DM,DEGREE}.
package bergamot

import (
	"context"
	"log"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

const touchDev = "/dev/input/event1" // aw933xx: swipe zones emit EV_KEY 114/115/582

// New builds the Yandex Station Mini 3 driver.
func New(opts platform.Options) (platform.Station, error) {
	return newStation(opts, "")
}

func newStation(opts platform.Options, sysfsLED string) (*station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelMini3),
		ctx:    ctx,
		cancel: cancel,
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice: "default",
		CaptureDevice:  "default",
		DefaultRate:    48000,
		DefaultCh:      1,
		Chime:          audio.ChimeActivation,
	}, opts.Logger)
	st.led = &fbRing{}
	st.display = common.NewSegmentClock(opts.Logger, common.SegmentClockConfig{
		Name:      "bergamot clock",
		Prefix:    "bergamot:white:clock",
		ProbeLoc:  "A0",
		Uppercase: true,
		ZeroBased: true,
		SysfsRoot: sysfsLED,
		CenterSymbols: map[rune][]string{
			':': {"DH", "DL"},
			'-': {"DM"},
		},
		DegreeLoc: "DEGREE",
		ExtraLocs: []string{"DH", "DL", "DM", "DEGREE"},
	})
	st.input = evdev.NewMultiInput(16)
	resolvedTouch := touchDev
	if p, ok := evdev.FindByName("", "aw933xx"); ok {
		resolvedTouch = p
	}
	// NOTE: do not grab the device; maind reads the same stream.
	// YSE #97442: center touch EV_KEY 582 means activate (ButtonAction), not pause.
	st.input.Add(evdev.New(opts.Logger, resolvedTouch, st.input.Channel(), nil, evdev.WithActionKey582()))
	return st, nil
}

// station is the driver profile for Yandex Station Mini 3.
type station struct {
	lg      *log.Logger
	caps    capability.Device
	audio   *alsa.Audio
	led     *fbRing
	display *common.SegmentClock
	input   *evdev.MultiInput
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelMini3 }
func (s *station) Platform() string                { return device.PlatformBergamot }
func (s *station) Name() string                    { return "Yandex Station Mini 3" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return s.display }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[station-mini-3] initializing bergamot hardware")
	s.input.Start(s.ctx)
	return nil
}

// Close releases all hardware resources held by the driver.
func (s *station) Close() error {
	s.cancel()
	s.input.Stop()
	_ = s.audio.StopPlayback()
	_ = s.led.Stop()
	return nil
}
