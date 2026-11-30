// Package midi implements the Yandex Station Midi (cucumber) driver.
//
// Verified against YNDX-00054 firmware (dd7c72de3aa67fb8):
//   - ALSA audio: 96 kHz 8ch capture on "default" (pcm.loopback hw:0,2),
//     mics[0..3] decimated to 16 kHz mono / raw 4ch + refs[4..7] for AEC,
//     'Loopback PDM Gain' 0..24.
//   - Evdev input: "awinic_sar" (582=Action, 114=Vol-, 115=Vol+) and "mute"
//     (KEY_MUTE=113 / SW_MUTE=14).
//   - LEDs & clock: cucumber:red/green/blue:ring{1..24}, logo{1..6}, and
//     optional front clock cucumber:white:clock-{a1..g4,p3,q3,deg}.
package midi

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
	sarDeviceName  = "awinic_sar"
	muteDeviceName = "mute"
)

// New builds the Yandex Station Midi driver.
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
		caps:   common.Caps(device.ModelMidi),
		ctx:    ctx,
		cancel: cancel,
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice:        "default",
		CaptureDevice:         "default",
		CaptureRate:           96000,
		CaptureChannels:       8,
		CaptureOutputRate:     16000,
		CaptureOutputChannels: 1,
		CaptureTransform:      alsa.DecimateTo16kMono(96000, 8, []int{0, 1, 2, 3}),
		RawCaptureDevice:      "default",
		RawCaptureRate:        96000,
		RawCaptureChannels:    8,
		RawCaptureTransform:   alsa.ChannelPicker(8, []int{0, 1, 2, 3}),
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 96000,
			Channels:   4,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ch,
		},
		AECDevice:   "default",
		AECRate:     96000,
		AECChannels: 8,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 96000,
			Channels:   8,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ref4Raw8Ch,
		},
		MicGainControl: "Loopback PDM Gain",
		MicGainMin:     0,
		MicGainMax:     24,
		DefaultRate:    48000,
		DefaultCh:      2,
		Chime:          audio.ChimeActivation,
	}, opts.Logger)

	st.led = &ledRing{lg: opts.Logger}
	st.display = newClockDisplay(opts.Logger)

	st.input = evdev.NewMultiInput(16)
	if sarPath, ok := evdev.FindByName(sysfsInputRoot, sarDeviceName); ok {
		st.input.Add(evdev.New(opts.Logger, sarPath, st.input.Channel(), nil, evdev.WithActionKey582()))
	} else {
		opts.Logger.Printf("[station-midi] evdev device %q not found in sysfs", sarDeviceName)
	}
	if mutePath, ok := evdev.FindByName(sysfsInputRoot, muteDeviceName); ok {
		st.input.Add(evdev.New(opts.Logger, mutePath, st.input.Channel(), nil, evdev.WithSwitchMute(), evdev.WithMuteState(st.input.SetMuteState)))
	} else {
		opts.Logger.Printf("[station-midi] evdev device %q not found in sysfs", muteDeviceName)
	}
	return st, nil
}

type station struct {
	lg      *log.Logger
	caps    capability.Device
	audio   *alsa.Audio
	led     *ledRing
	display *clockDisplay
	input   *evdev.MultiInput
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *station) ID() string                      { return device.ModelMidi }
func (s *station) Platform() string                { return device.PlatformCucumber }
func (s *station) Name() string                    { return "Yandex Station Midi" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return s.display }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}
func (s *station) LED() platform.LEDSubsystem { return s.led }

func (s *station) Init(ctx context.Context) error {
	s.lg.Printf("[station-midi] initializing cucumber hardware")
	s.input.Start(s.ctx)
	return nil
}

func (s *station) Close() error {
	s.cancel()
	s.input.Stop()
	_ = s.audio.StopPlayback()
	_ = s.led.Stop()
	return nil
}
