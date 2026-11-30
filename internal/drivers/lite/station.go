// Package lite implements the Yandex Station Lite (yandexmicro)
// driver: 3-ring sysfs LED with firmware pattern fallback, touch
// buttons and the microphone switch over evdev, and the PDM microphone
// array through ALSA.
package lite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"sync"
	"time"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

// Stock firmware locations on the device. The firmware's assistant
// userland lives under /system/vendor/quasar; led_util is its pattern
// player binary and .led files ship in ledpatterns. These are hardware
// paths of the shipped firmware, not references to any other project.
const (
	ledUtilPath    = "/system/vendor/quasar/led_util"
	patternDir     = "/system/vendor/quasar/ledpatterns"
	volumeScript   = "/system/vendor/quasar/set_volume.sh"
	pdmDevice      = "hw:0,1"
	micSwitchDev   = "/dev/input/event0"
	touchButtonDev = "/dev/input/event1"
)

// New builds the Yandex Station Lite driver.
func New(opts platform.Options) (platform.Station, error) {
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())

	st := &station{
		lg:     opts.Logger,
		caps:   common.Caps(device.ModelLite),
		ctx:    ctx,
		cancel: cancel,
	}
	volumeStatePath := opts.LiteVolumeStatePath
	if volumeStatePath == "" {
		volumeStatePath = "/data/quasar/data/last_vendor_volume"
	}
	muteStatePath := opts.LiteMuteStatePath
	if muteStatePath == "" && opts.LiteVolumeStatePath != "" {
		muteStatePath = opts.LiteVolumeStatePath + ".mute.json"
	}
	st.audio = alsa.New(alsa.Config{
		PlaybackDevice:      "default",
		CaptureDevice:       pdmDevice,
		DefaultRate:         48000,
		DefaultCh:           2,
		DuplicateMono:       true, // NTP8910A amplifier requires stereo
		WrapRawAsWAV:        true,
		PostEOFDrainTimeout: 1500 * time.Millisecond,
		Chime:               audio.ChimeActivation,
		// Hardware ALSA switch "SPK mute" (numid=177, ntp8910a 1-002a) on stock
		// Station Micro v1.2 kernel 4.9.68 accepts writes with exit 0, continues
		// playing audio, and reads back [off] unconditionally. Do not advertise it
		// as hardware mute; use system-wide ALSA softvol Master ("soft_volume")
		// fallback so YASS, Spotify Soloist, and BlueALSA A2DP are all silenced.
		VolumeMuteFallback: true,
		MuteStatePath:      muteStatePath,
		// Station Micro v1.2 ALSA /etc/asound.conf routes default playback through
		// "soft_volume" (Master) shared with YASS, Spotify Soloist, and bluealsa-aplay.
		SharedOutputMixer: true,
		VolumeScript:      volumeScript,
		VolumeStatePath:   volumeStatePath,
		// Microphone path gain: the PDM amplifier control, observed on
		// Station Micro v1.2 (Amlogic AXG). Init() must not touch it;
		// applications apply it explicitly via MicrophoneGainController.
		MicGainControl: "PDM Gain",
		MicGainMin:     0,
		MicGainMax:     48,
		// Standard capture: 48 kHz 8-channel decimated to 16 kHz mono.
		CaptureRate:           48000,
		CaptureChannels:       8,
		CaptureOutputRate:     16000,
		CaptureOutputChannels: 1,
		CaptureTransform: func(src io.ReadCloser, cmd *exec.Cmd, cancel context.CancelFunc) io.ReadCloser {
			return newPDMReader(src, cmd, cancel)
		},
		// Raw multichannel capture: 4 physical microphones extracted from 8ch hardware stream @ 48kHz S16_LE.
		RawCaptureDevice:    pdmDevice,
		RawCaptureRate:      48000,
		RawCaptureChannels:  8,
		RawCaptureTransform: alsa.ChannelPicker(8, []int{0, 2, 4, 6}),
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   4,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ch,
		},
		// AEC capture: 6 channels @ 48kHz S16_LE from ALSA multi_capture (4 mics + 2 loopback reference).
		AECDevice:   "multi_capture",
		AECRate:     48000,
		AECChannels: 6,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   6,
			Format:     "S16_LE",
			Layout:     hal.LayoutMicsLoopback6Ch,
		},
	}, opts.Logger)
	st.led = &ledRing{
		lg:          opts.Logger,
		ledUtilPath: ledUtilPath,
		patternDir:  patternDir,
		proc:        common.NewPatternPlayer(),
	}
	events := make(chan hal.InputEvent, 16)
	st.input = &touchInput{
		lg:     opts.Logger,
		events: events,
	}
	st.input.mic = evdev.New(opts.Logger, micSwitchDev, events, nil, evdev.WithLatchedMuteKey(), evdev.WithMuteState(st.input.setMuteState))
	st.input.touch = evdev.New(opts.Logger, touchButtonDev, events, nil)
	return st, nil
}

// station is the driver profile for Yandex Station Lite.
type station struct {
	lg       *log.Logger
	caps     capability.Device
	audio    *alsa.Audio
	led      *ledRing
	input    *touchInput
	ctx      context.Context
	cancel   context.CancelFunc
	runMixer func(args ...string) error // optional command seam for hardware-free Init tests
}

func (s *station) ID() string                      { return device.ModelLite }
func (s *station) Platform() string                { return device.PlatformYandexMicro }
func (s *station) Name() string                    { return "Yandex Station Lite" }
func (s *station) Capabilities() capability.Device { return s.caps }
func (s *station) Audio() hal.AudioController      { return s.audio }
func (s *station) Input() hal.InputController      { return s.input }
func (s *station) Display() hal.DisplayController  { return common.NoDisplay{} }
func (s *station) System() hal.SystemController {
	return common.NewSystem(s.caps, s.ID(), s.Platform(), s.Name())
}

// LED returns the driver's low-level LED subsystem.
func (s *station) LED() platform.LEDSubsystem { return s.led }

// Init prepares the internal driver state and starts input listeners.
// It deliberately does NOT alter hardware mixer settings (volume, gain, mute),
// ensuring side-effect-free discovery and coexistence with other processes.
func (s *station) Init(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.lg.Printf("[station-lite] initializing Amlogic AXG hardware interfaces")
	s.input.start(s.ctx)
	return nil
}

// ApplyRecommendedMixer applies recommended hardware amplifier unmute and
// microphone gain settings. Applications may call this explicitly when they
// intend to take control of audio hardware.
func (s *station) ApplyRecommendedMixer(ctx context.Context) error {
	mixer := s.runMixer
	if mixer == nil {
		mixer = func(args ...string) error {
			return exec.CommandContext(ctx, "amixer", args...).Run()
		}
	}
	var errs []error
	if err := mixer("sset", "PDM Gain", "36"); err != nil {
		errs = append(errs, fmt.Errorf("set PDM Gain: %w", err))
	}
	if err := mixer("sset", "SPK mute", "off"); err != nil {
		errs = append(errs, fmt.Errorf("unmute SPK: %w", err))
	}
	return errors.Join(errs...)
}

// Close releases all hardware resources held by the driver.
func (s *station) Close() error {
	s.cancel()
	s.input.stop()
	_ = s.audio.Close()
	_ = s.led.Stop()
	return nil
}

// touchInput fans out touch button and microphone switch events.
type touchInput struct {
	lg     *log.Logger
	events chan hal.InputEvent
	mic    *evdev.Listener
	touch  *evdev.Listener

	mu    sync.RWMutex
	muted bool
	known bool

	closeOnce sync.Once
}

func (i *touchInput) setMuted(muted bool) {
	i.setMuteState(muted, true)
}

func (i *touchInput) setMuteState(muted, known bool) {
	i.mu.Lock()
	i.muted = muted
	i.known = known
	i.mu.Unlock()
}

func (i *touchInput) start(ctx context.Context) {
	i.mic.Start(ctx)
	i.touch.Start(ctx)
}

// stop cancels the listeners and closes the event stream so downstream
// consumers (event forwarders, hubs) terminate.
func (i *touchInput) stop() {
	i.mic.Stop()
	i.touch.Stop()
	i.closeOnce.Do(func() { close(i.events) })
}

func (i *touchInput) Events() <-chan hal.InputEvent { return i.events }

func (i *touchInput) IsMicMuted() bool {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.muted
}

func (i *touchInput) MicMuteState() (bool, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.muted, i.known
}
