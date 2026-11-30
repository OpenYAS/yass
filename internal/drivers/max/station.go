// Package max implements the Yandex Station Max
// (yandexstation_2 board, Amlogic S905X2, Android 9) driver.
// Station 1 is a distinct model; its hardware support is not established here.
//
// Hardware facts verified by the community on a live device
// (Yandex Station Extended, msg 134950/135631, rubcut's quasar-daemon):
// the LED ring is the Android framebuffer /dev/graphics/fb5 (24x1,
// RGB888, stride 72), the panel emits KEY_VOICECOMMAND (582) and
// SW_MUTE_DEVICE (14) on event0, and the rotary ring emits
// KEY_PAGEUP/PAGEDOWN (104/109) on event2. The stock firmware ships no
// amixer (tinymix2 only), so volume control may need the software
// mixer or vendor tools.
package max

import (
	"context"
	"log"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

const (
	panelDev  = "/dev/input/event0" // gpio_keypad: 582 + SW_MUTE_DEVICE (14)
	rotaryDev = "/dev/input/event2" // rotary-volume: KEY_PAGEUP/PAGEDOWN
)

// New builds the Yandex Station Max driver.
func New(opts platform.Options) (platform.Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelMax),
		ctx:    ctx,
		cancel: cancel,
	}
	// Stock Max Android 9 ships no amixer/arecord; use direct Linux ALSA ioctls
	// on /dev/snd/controlC0 and /dev/snd/pcmC0D1c (16ch @ 48 kHz S16_LE),
	// falling back to SoftwareMixer when Max mixer controls are absent.
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice:       "default",
		DefaultRate:          48000,
		DefaultCh:            2,
		Chime:                audio.ChimeActivation,
		SoftwareMixer:        true,
		KernelControlPath:    "/dev/snd/controlC0",
		KernelVolumeControls: []string{"Woofer Master Playback Volume", "Tweeters Master Playback Volume"},
		KernelMuteControls:   []string{"Woofer Master Playback Switch", "Tweeters Master Playback Switch"},
		KernelUnmuteControls: []alsa.KernelControlValue{
			{Control: "Woofer STBY Switch", Value: 0},
			{Control: "Tweeters STBY Switch", Value: 0},
		},
		DirectCapturePath:         "/dev/snd/pcmC0D1c",
		DirectCapturePeriodFrames: 1024,
		DirectCapturePeriods:      4,
		CaptureRate:               48000,
		CaptureChannels:           16,
		CaptureOutputRate:         16000,
		CaptureOutputChannels:     1,
		CaptureTransform:          alsa.DecimateTo16kMono(48000, 16, []int{0, 1, 2, 3, 4, 5, 6}),
		RawCaptureRate:            48000,
		RawCaptureChannels:        16,
		RawCaptureTransform:       alsa.ChannelPicker(16, []int{0, 1, 2, 3, 4, 5, 6}),
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   7,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics7Ch,
		},
		DirectAECPath: "/dev/snd/pcmC0D1c",
		AECRate:       48000,
		AECChannels:   16,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   16,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics7Ref4Raw16Ch,
		},
	}, opts.Logger)
	st.led = &ledRing{lg: opts.Logger}
	st.display = fbscreen.New(opts.Logger, fbscreen.Config{})
	st.input = evdev.NewMultiInput(16)
	events := st.input.Channel()
	// The panel's 582 is KEY_VOICECOMMAND (the Alice button), not a
	// play/pause zone like on the Lite touch strip.
	resolvedPanel := panelDev
	if p, ok := evdev.FindByName("", "gpio_keypad"); ok {
		resolvedPanel = p
	}
	resolvedRotary := rotaryDev
	if r, ok := evdev.FindByName("", "rotary-volume"); ok {
		resolvedRotary = r
	}
	st.input.Add(
		evdev.New(opts.Logger, resolvedPanel, events, nil, evdev.WithActionKey582(), evdev.WithSwitchMute(), evdev.WithMuteState(st.input.SetMuteState)),
		evdev.New(opts.Logger, resolvedRotary, events, nil),
	)
	if remotePath, ok := evdev.FindByName("", "Yandex Remote 2"); ok {
		st.input.Add(evdev.New(opts.Logger, remotePath, events, nil, evdev.WithActionKey582()))
	}
	return st, nil
}

// station is the driver profile for Yandex Station Max.
type station struct {
	lg      *log.Logger
	caps    capability.Device
	audio   *alsa.Audio
	led     *ledRing
	input   *evdev.MultiInput
	display *fbscreen.Screen
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelMax }
func (s *station) Platform() string                { return device.PlatformYandexMax }
func (s *station) Name() string                    { return "Yandex Station Max" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return s.display }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}

// LED returns the ring driver backed by the fb5 framebuffer.
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[station-max] initializing yandexstation_2 hardware")
	s.input.Start(s.ctx)
	return nil
}

// Close releases all hardware resources held by the driver.
func (s *station) Close() error {
	s.cancel()
	s.input.Stop()
	_ = s.display.Close()
	_ = s.audio.Close()
	_ = s.led.Stop()
	return nil
}
