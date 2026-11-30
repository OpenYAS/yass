// Package pickle implements the Yandex Station Mini 3 Pro driver.
// Verified facts from firmware dump pickle-system.ext4 (/etc/quasar-board,
// /etc/asound.conf, /etc/hardvold.config, /etc/init.d/S94alsa):
//   - Board identifier: "pickle" (arm64/arm Yocto Linux, AML-AUGESOUND)
//   - Playback: ALSA "default" -> dmix "speakers" (hw:0,0, 2ch)
//   - Capture: ALSA "default" -> "loopback" (hw:0,2; hw:0,1 is 4ch mics)
//   - Amplifier mute control: "speaker Acm8625 AMP mute status" (1=muted, 0=unmuted)
//   - Master volume: hardvold / ALSA "Master Playback Volume" (0..255)
//
// Items past the truncated 52 MiB dump boundary (quasar.cfg channel map,
// sysfs LED ring node names, AW21036 clock node mapping, and evdev button
// keycodes) are intentionally left unimplemented and unclaimed.
package pickle

import (
	"context"
	"log"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

// New builds the Yandex Station Mini 3 Pro driver.
func New(opts platform.Options) (platform.Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelMini3Pro),
		ctx:    ctx,
		cancel: cancel,
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice: "default",
		CaptureDevice:  "default",
		DefaultRate:    48000,
		DefaultCh:      2,
		Chime:          audio.ChimeActivation,
		MuteControl:    "speaker Acm8625 AMP mute status",
		MuteInverted:   true,
		VolumeSettleMs: 100,
	}, opts.Logger)
	st.input = common.NewInertInput()
	return st, nil
}

type station struct {
	lg     *log.Logger
	caps   capability.Device
	audio  *alsa.Audio
	input  *common.InertInput
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelMini3Pro }
func (s *station) Platform() string                { return device.PlatformPickle }
func (s *station) Name() string                    { return "Yandex Station Mini 3 Pro" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return common.NoDisplay{} }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}
func (s *station) LED() platform.LEDSubsystem { return common.NoLED{} }

func (s *station) Init(context.Context) error {
	s.lg.Printf("[station-mini-3-pro] initializing pickle hardware (LED/evdev/AEC unverified)")
	return nil
}

func (s *station) Close() error {
	s.cancel()
	_ = s.audio.Close()
	return nil
}
