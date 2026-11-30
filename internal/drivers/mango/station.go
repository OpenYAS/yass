// Package mango implements the Station Street profile.
package mango

import (
	"context"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

const ampMute = "speaker Acm8625 AMP mute status"

type station struct {
	audio *alsa.Audio
	input *common.InertInput
	caps  capability.Device
}

func New(opts platform.Options) (platform.Station, error) {
	return &station{
		audio: alsa.New(audioConfig(), opts.Logger),
		input: common.NewInertInput(),
		caps:  common.Caps(device.ModelStreet),
	}, nil
}

func audioConfig() alsa.Config {
	// Primary firmware (yandex-station-street-clean.zip rootfs.tar):
	//   - etc/asound.conf: playback "speakers" -> plug -> dmix(hw:0,1, 2ch);
	//     capture "default" -> "dsp" (type dspsound, LOOPBACK, use_vad "okay").
	//   - usr/lib/alsa-lib/libasound_module_pcm_dspsound.so (_snd_pcm_dspsound_open):
	//     accepts S16_LE RW_INTERLEAVED at 48000/16000 Hz, 2..1024 ch via dsp_service.
	//   - system/vendor/quasar/quasar.cfg (audiod): inRate=16000, micChannels=3,
	//     spkChannels=2, vadChannels=1, mainChannel="vqe_0".
	// Keep playback through ALSA dmix (DirectPlaybackPath remains opt-in/empty) and
	// leave capture, /dev/fb0+/dev/fb1 LEDs, and /dev/input/event1 buttons unclaimed
	// until DSP slot order, sysfs LED node mapping, and evdev keycodes are verified.
	return alsa.Config{
		PlaybackDevice:       "speakers",
		DefaultRate:          48000,
		DefaultCh:            2,
		Chime:                audio.ChimeActivation,
		KernelControlPath:    "/dev/snd/controlC0",
		KernelVolumeControls: []string{"Master Playback Volume"},
		KernelMuteControls:   []string{ampMute},
		KernelMuteInverted:   true,
		MuteControl:          ampMute,
		MuteInverted:         true,
	}
}

func (s *station) ID() string                      { return device.ModelStreet }
func (s *station) Platform() string                { return device.PlatformMango }
func (s *station) Name() string                    { return "Yandex Station Street" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return common.NoDisplay{} }
func (s *station) LED() platform.LEDSubsystem      { return common.NoLED{} }
func (s *station) Init(context.Context) error      { return nil }
func (s *station) Close() error                    { return s.audio.Close() }
func (s *station) System() hal.SystemController {
	return &system{System: common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())}
}
