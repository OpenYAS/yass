// Package station2 implements the Yandex Station 2 (yandexmidi / YNDX-00051) driver.
//
// Verified against primary firmware 0.369.1.46.4778263334 (yandex-station-midi-backup.zip,
// dt model "Yandex Station Midi", compatible "yandex,station-midi" "amlogic,axg", kernel 4.9.68):
//   - ALSA audio (etc/asound.conf, etc/alsa-audio-diagnostics/devices/yandexmidi.json):
//     playback "default" (dmix_spk_plug -> hw:0,0 stereo 48 kHz); capture "default"
//     (hw_feedback_and_mics -> route hw:0,2 16ch -> 7ch @ 48 kHz S16_LE: channels 0..3 mics,
//     4..5 speaker feedback references from S40adc loopback, channel 6 auxiliary slot).
//   - Mixer (etc/hardvold.config, snd-soc-sy6045s.ko / tas5825m): "Master Playback Volume" (0..255).
//   - LED panel (gowin_led_device.ko): /dev/fb0 ("YNDX LED screen", 89x1 32bpp XRGB8888, 356 B).
//   - Evdev input (maind RVA 0xd08734 / 0x513b00; gowin_led_device "led_panel"):
//     /dev/input/event0 emitting 582 (ACTIVATE -> ButtonAction), 114/115 (Vol-/Vol+),
//     and 113/SW_MUTE(14) (mic mute). Not hardware-verified on a live Station 2 unit yet.
package station2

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

const (
	panelInputName = "led_panel"
	defaultInput   = "/dev/input/event0"
)

// New builds the Yandex Station 2 driver profile.
func New(opts platform.Options) (platform.Station, error) {
	return newStation(opts, "")
}

func newStation(opts platform.Options, sysfsInputRoot string) (*station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelStation2),
		ctx:    ctx,
		cancel: cancel,
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice:        "default",
		DefaultRate:           48000,
		DefaultCh:             2,
		Chime:                 audio.ChimeActivation,
		KernelControlPath:     "/dev/snd/controlC0",
		KernelVolumeControls:  []string{"Master Playback Volume"},
		CaptureDevice:         "default",
		CaptureRate:           48000,
		CaptureChannels:       7,
		CaptureOutputRate:     16000,
		CaptureOutputChannels: 1,
		CaptureTransform:      alsa.DecimateTo16kMono(48000, 7, []int{0, 1, 2, 3}),
		RawCaptureDevice:      "default",
		RawCaptureRate:        48000,
		RawCaptureChannels:    7,
		RawCaptureTransform:   alsa.ChannelPicker(7, []int{0, 1, 2, 3}),
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   4,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ch,
		},
		AECDevice:   "default",
		AECRate:     48000,
		AECChannels: 7,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   7,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ref2Raw7Ch,
		},
	}, opts.Logger)

	st.led = &fbPanel{}
	st.input = evdev.NewMultiInput(16)
	if devPath, ok := evdev.FindByName(sysfsInputRoot, panelInputName); ok {
		st.input.Add(evdev.New(opts.Logger, devPath, st.input.Channel(), nil,
			evdev.WithActionKey582(), evdev.WithSwitchMute(), evdev.WithMuteState(st.input.SetMuteState)))
	} else if sysfsInputRoot == "" {
		st.input.Add(evdev.New(opts.Logger, defaultInput, st.input.Channel(), nil,
			evdev.WithActionKey582(), evdev.WithSwitchMute(), evdev.WithMuteState(st.input.SetMuteState)))
	} else {
		opts.Logger.Printf("[station-2] evdev device %q not found in sysfs", panelInputName)
	}
	return st, nil
}

type station struct {
	lg     *log.Logger
	caps   capability.Device
	audio  *alsa.Audio
	led    *fbPanel
	input  *evdev.MultiInput
	ctx    context.Context
	cancel context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelStation2 }
func (s *station) Platform() string                { return device.PlatformYandexMidi }
func (s *station) Name() string                    { return "Yandex Station 2" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return common.NoDisplay{} }
func (s *station) LED() platform.LEDSubsystem      { return s.led }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}

func (s *station) Init(context.Context) error {
	s.lg.Printf("[station-2] initializing yandexmidi hardware (NOT VERIFIED HW)")
	s.input.Start(s.ctx)
	return nil
}

func (s *station) Close() error {
	s.cancel()
	s.input.Stop()
	_ = s.led.Stop()
	return s.audio.Close()
}
