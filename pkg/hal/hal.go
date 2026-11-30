// Package hal defines the hardware abstraction contracts of YASS.
//
// A HAL implementation exposes the hardware subsystems of one specific
// device model (LED, audio, input, display, system). Applications and
// plugins program against these interfaces only; they never touch
// model-specific driver internals. The bundled mock implementation
// (NewMockStationHAL) allows development and testing without hardware.
package hal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

var (
	// ErrUnsupported is returned when the requested operation is not
	// supported by the current hardware model. Callers must treat it as
	// an expected, recoverable outcome.
	ErrUnsupported = errors.New("unsupported")
	// ErrUnavailable is returned when the requested subsystem is
	// temporarily unavailable (for example the audio device disappeared).
	ErrUnavailable = errors.New("unavailable")
	// ErrBusy is returned when a requested subsystem or device node is
	// exclusively occupied by another process (for example ALSA capture without dsnoop).
	ErrBusy = errors.New("device or resource busy")
	// ErrMuteUnverified is returned when a mute operation or readback cannot
	// prove that the audio output actually reached the requested mute state.
	ErrMuteUnverified = errors.New("mute state could not be verified")
	// ErrMutePartial is returned when multi-channel or multi-amplifier mute
	// controls disagree (some muted, some unmuted).
	ErrMutePartial = fmt.Errorf("%w: partial mute across channels/amplifiers", ErrMuteUnverified)
)

// MuteMode describes how speaker mute is backed and verified.
type MuteMode string

const (
	MuteModeHardware       MuteMode = "hardware"
	MuteModeSoftwareVolume MuteMode = "software_volume"
	MuteModePartial        MuteMode = "partial"
	MuteModeUnknown        MuteMode = "unknown"
	MuteModeUnsupported    MuteMode = "unsupported"
	MuteModeUnavailable    MuteMode = "unavailable"
)

// MuteState distinguishes requested state, confirmed hardware state, software
// volume fallback state, unknown state, unsupported, and unavailable subsystems.
type MuteState struct {
	Requested *bool    `json:"requested,omitempty"`
	Muted     bool     `json:"muted"`
	Known     bool     `json:"known"`
	Hardware  bool     `json:"hardware"`
	Software  bool     `json:"software"`
	Mode      MuteMode `json:"mode"`
	Error     string   `json:"error,omitempty"`
}

// MuteStatusController is an optional extension of AudioController exposing
// verified hardware vs software-fallback mute status.
type MuteStatusController interface {
	AudioController
	MuteStatus() MuteState
}

// Button names reported in InputEvent.Button.
const (
	ButtonMicMute     = "mic_mute"    // hardware microphone switch
	ButtonVolumeUp    = "volume_up"   // volume up button
	ButtonVolumeDown  = "volume_down" // volume down button
	ButtonPlayPause   = "play_pause"  // play/pause button
	ButtonAction      = "action"      // voice assistant button
	ButtonScreenSaver = "screensaver" // panel arc/circle gesture (Station 3)
)

// InputEvent carries a button press, release or encoder rotation.
type InputEvent struct {
	Button  string    `json:"button"`  // one of the Button* constants
	Pressed bool      `json:"pressed"` // true on press, false on release
	Delta   int       `json:"delta"`   // encoder step, 0 for plain buttons
	Time    time.Time `json:"time"`
}

// SystemInfo describes the identity of a hardware platform.
type SystemInfo struct {
	ID       string   `json:"id"`       // "station-lite", "station-mini", "station-midi", "station-max", "generic"
	Platform string   `json:"platform"` // "yandexmicro", "yandexmini", "cucumber", "yandexmax", "generic"
	Name     string   `json:"name"`     // human-readable model name
	Model    string   `json:"model"`
	Version  string   `json:"version"`
	Features []string `json:"features"`
}

// SystemStats holds dynamic system metrics. Fields are zero when the
// underlying platform cannot provide them (for example /proc is missing).
type SystemStats struct {
	UptimeSec  int64         `json:"uptime_sec"`
	LoadAvg1   float64       `json:"load_avg_1"`
	LoadAvg5   float64       `json:"load_avg_5"`
	LoadAvg15  float64       `json:"load_avg_15"`
	MemTotalKB int64         `json:"mem_total_kb"`
	MemAvailKB int64         `json:"mem_avail_kb"`
	CPUArch    string        `json:"cpu_arch"`
	NumCPU     int           `json:"num_cpu"`
	OS         string        `json:"os"`
	Battery    *BatteryStats `json:"battery,omitempty"`
}

// BatteryStats reports the values supplied by the kernel for a present battery.
type BatteryStats struct {
	CapacityPercent *int   `json:"capacity_percent,omitempty"`
	Status          string `json:"status,omitempty"`
	HealthPercent   *int   `json:"health_percent,omitempty"`
	CycleCount      *int   `json:"cycle_count,omitempty"`
	IsPD            *bool  `json:"is_pd,omitempty"`
	PDProtocol      string `json:"pd_protocol,omitempty"`
}

// AudioController exposes the speaker and microphone path of a station.
type AudioController interface {
	Volume() (int, error)
	SetVolume(vol int) error
	IsMuted() (bool, error)
	SetMuted(muted bool) error
	// PlayStream plays raw PCM (S16_LE) or WAV data. The format string
	// uses audio/x-pcm MIME parameters, e.g. "audio/x-pcm;rate=48000;channels=2".
	PlayStream(ctx context.Context, pcmData []byte, format string) error
	StopPlayback() error
	PlayChime(ctx context.Context, name string) error
	CaptureAvailable() bool
	// StartCapture returns a stream of S16_LE PCM samples from the
	// microphones. Reading blocks until ctx is done or Close is called.
	StartCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, error)
	PlaybackAvailable() bool
}

// MicrophoneGainController is an optional interface for models whose
// microphone path exposes a hardware gain control (e.g. the PDM Gain ALSA
// control on Station Lite). Applications type-assert the AudioController to
// it; models without such a control do not implement it (or return
// hal.ErrUnsupported).
//
// Microphone gain is independent from the microphone mute (InputController)
// and from the speaker volume/mute: changing it must not touch those.
type MicrophoneGainController interface {
	// SetMicrophoneGain applies the hardware microphone gain. Values outside
	// the model range are rejected with an error; a mixer failure is
	// returned as-is.
	SetMicrophoneGain(ctx context.Context, gain int) error
	// GetMicrophoneGain returns the last gain applied through this
	// controller in the current session. The driver does not invent state:
	// before the first successful SetMicrophoneGain (or when the underlying
	// mixer cannot report a trustworthy value) it returns an error — the
	// limitation is documented per driver.
	GetMicrophoneGain(ctx context.Context) (int, error)
	// MicrophoneGainRange reports the supported [min, max] gain values.
	MicrophoneGainRange() (min int, max int)
}

// MicGainSource identifies where an observed microphone gain reading came from.
type MicGainSource string

const (
	// MicGainHardware indicates a live reading from the hardware/kernel mixer control.
	MicGainHardware MicGainSource = "hardware"
	// MicGainCached indicates only the last value written by this process is known.
	MicGainCached MicGainSource = "cached"
	// MicGainUnknown indicates neither live hardware readback nor local write was observed.
	MicGainUnknown MicGainSource = "unknown"
)

// MicGainStatus distinguishes confirmed hardware readback from process-local cached writes
// and reports availability/support explicitly.
type MicGainStatus struct {
	Min       int           `json:"min"`
	Max       int           `json:"max"`
	Gain      int           `json:"gain,omitempty"`
	Source    MicGainSource `json:"source"`
	Supported bool          `json:"supported"`
	Available bool          `json:"available"`
}

// MicrophoneGainStatusController is an optional extension of MicrophoneGainController
// that distinguishes live hardware readback from local cached writes.
type MicrophoneGainStatusController interface {
	MicrophoneGainController
	MicrophoneGainState(ctx context.Context) (MicGainStatus, error)
}

// StreamAudioController is an optional interface implemented by audio controllers
// that support streaming audio playback directly from an io.Reader without
// loading the entire payload into memory.
type StreamAudioController interface {
	AudioController
	// PlayReader streams raw PCM (S16_LE) or WAV audio from r to the
	// playback device without buffering the whole payload in memory.
	//
	// Ownership contract: the implementation takes temporary READ ownership
	// of r for the duration of the call and never closes it on success or on
	// a natural EOF — closing remains the caller's responsibility. If ctx is
	// cancelled while a Read on r is blocked and r implements io.Closer, the
	// implementation closes r (at most once) to unblock the pending read;
	// callers must tolerate this Close racing with completion. A reader that
	// does not implement io.Closer cannot be interrupted: PlayReader then
	// blocks until the reader unblocks on its own, even after ctx is
	// cancelled.
	PlayReader(ctx context.Context, r io.Reader, format string) error
}

// Audio layout identifiers for multichannel capture.
const (
	LayoutMono             = "mono"
	LayoutStereo           = "stereo"
	LayoutMics4Ch          = "mics_4ch"
	LayoutMics6Ch          = "mics_6ch"
	LayoutMics7Ch          = "mics_7ch"
	LayoutRaw8Ch           = "raw_8ch"
	LayoutMicsLoopback6Ch  = "mics_4ch_loopback_2ch"
	LayoutMics4Ref2Raw7Ch  = "mics_4ch_ref_2ch_raw_7ch"
	LayoutMics4Ref4Raw8Ch  = "mics_4ch_ref_4ch_raw_8ch"
	LayoutMics6Ref5Raw13Ch = "mics_6ch_ref_5ch_raw_13ch"
	LayoutMics7Ref4Raw16Ch = "mics_7ch_ref_4ch_raw_16ch"
)

// AudioStreamInfo describes audio capture stream dimensions and layout.
type AudioStreamInfo struct {
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
	Format     string `json:"format"`
	Layout     string `json:"layout"`
}

// MultichannelAudioController extends AudioController for devices supporting
// raw multichannel recording and synchronized AEC reference streams.
type MultichannelAudioController interface {
	AudioController
	// NativeStreamInfo reports the primary hardware multichannel capture format.
	NativeStreamInfo() AudioStreamInfo
	// StartRawCapture starts capturing the multichannel audio stream from hardware
	// without downmixing to mono.
	StartRawCapture(ctx context.Context) (io.ReadCloser, AudioStreamInfo, error)
	// AECReferenceAvailable reports whether hardware loopback/AEC reference capture is available.
	AECReferenceAvailable() bool
	// StartAECCapture starts capturing a synchronized multichannel stream containing both
	// microphone signals and speaker playback loopback reference channels.
	StartAECCapture(ctx context.Context) (io.ReadCloser, AudioStreamInfo, error)
}

// AudioFormatCapabilities describes runtime audio playback, capture, and
// mixer capabilities exposed by a station driver.
type AudioFormatCapabilities struct {
	PlaybackAvailable     bool             `json:"playback_available"`
	PlaybackRate          int              `json:"playback_rate,omitempty"`
	PlaybackChannels      int              `json:"playback_channels,omitempty"`
	PlaybackFormat        string           `json:"playback_format,omitempty"`
	CaptureAvailable      bool             `json:"capture_available"`
	CaptureRate           int              `json:"capture_rate,omitempty"`
	CaptureChannels       int              `json:"capture_channels,omitempty"`
	CaptureFormat         string           `json:"capture_format,omitempty"`
	MuteAvailable         bool             `json:"mute_available"`
	HardwareMuteAvailable bool             `json:"hardware_mute_available"`
	MuteMode              MuteMode         `json:"mute_mode,omitempty"`
	MixerTopologyKnown    bool             `json:"mixer_topology_known,omitempty"`
	SharedOutputMixer     bool             `json:"shared_output_mixer,omitempty"`
	MicGainAvailable      bool             `json:"mic_gain_available"`
	Multichannel          bool             `json:"multichannel"`
	AECReference          bool             `json:"aec_reference"`
	RawStreamInfo         *AudioStreamInfo `json:"raw_stream_info,omitempty"`
}

// AudioFormatsController exposes audio format and capability metadata.
type AudioFormatsController interface {
	AudioController
	AudioFormats() AudioFormatCapabilities
}

// LedController exposes LED rings, panels and animations.
type LedController interface {
	SetRGB(r, g, b uint8) error
	// SetState applies a named semantic state such as "listening",
	// "thinking", "speaking", "muted", "volume", "error", "off".
	SetState(state string) error
	// PlayPattern starts a named firmware pattern, if the model has any.
	PlayPattern(name string) error
	// PlayPatternData parses a .led pattern description and animates it
	// until ctx is done, Stop is called or another animation replaces it.
	PlayPatternData(ctx context.Context, data string) error
	Stop() error
	RGBAvailable() bool
	PatternAvailable() bool
}

// AddressableLED extends LedController for devices equipped with multiple
// individually addressable LEDs (rings, lightbars, panels).
type AddressableLED interface {
	LedController
	// LEDCount returns the total number of individually addressable RGB LEDs.
	LEDCount() int
	// SetPixelRGB sets the color of the LED at index (0-based).
	// Returns an error if index is negative or >= LEDCount().
	SetPixelRGB(index int, r, g, b uint8) error
	// SetAllRGB sets colors for all LEDs in a single operation.
	// If len(colors) < LEDCount(), remaining LEDs are left unchanged.
	SetAllRGB(colors [][3]uint8) error
}

// InputController exposes hardware buttons, switches and encoders.
type InputController interface {
	// Events returns the stream of hardware input events. The channel is
	// owned by the HAL and closed when the HAL is closed.
	Events() <-chan InputEvent
	IsMicMuted() bool
}

// MicMuteStateController is an optional extension of InputController that
// distinguishes a verified unmuted microphone from an unreadable/uninitialized
// switch or key state (known=false).
type MicMuteStateController interface {
	MicMuteState() (muted bool, known bool)
}

// DisplayController exposes clock displays and segment matrices.
type DisplayController interface {
	SetText(text string) error
	Clear() error
	IsAvailable() bool
}

// DisplayInfo describes the geometry and kind of a station display.
type DisplayInfo struct {
	Available bool   `json:"available"`
	Kind      string `json:"kind"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Chars     int    `json:"chars,omitempty"`
}

// DisplayInfoController is an optional extension of DisplayController reporting
// display kind and geometry (e.g. character count or pixel matrix dimensions).
type DisplayInfoController interface {
	DisplayController
	DisplayInfo() DisplayInfo
}

// AudioState reports a snapshot of runtime audio status for HAL and IPC callers.
type AudioState struct {
	PlaybackAvailable     bool     `json:"playback_available"`
	Playing               bool     `json:"playing"`
	CaptureAvailable      bool     `json:"capture_available"`
	ActiveCaptures        int      `json:"active_captures"`
	Volume                int      `json:"volume"`
	VolumeKnown           bool     `json:"volume_known"`
	Muted                 bool     `json:"muted"`
	MuteKnown             bool     `json:"mute_known"`
	MuteAvailable         bool     `json:"mute_available"`
	HardwareMuteAvailable bool     `json:"hardware_mute_available"`
	SoftwareMuteActive    bool     `json:"software_mute_active"`
	MuteMode              MuteMode `json:"mute_mode,omitempty"`
	MuteRequested         *bool    `json:"mute_requested,omitempty"`
	MuteError             string   `json:"mute_error,omitempty"`
	SoftwareMixerActive   bool     `json:"software_mixer_active"`
	MixerTopologyKnown    bool     `json:"mixer_topology_known,omitempty"`
	SharedOutputMixer     bool     `json:"shared_output_mixer,omitempty"`
}

// AudioStateController is an optional extension of AudioController reporting live
// playback/capture state, mute status, and mixer mode.
type AudioStateController interface {
	AudioController
	AudioState() AudioState
}

// InputState reports hardware input switches and verified button capabilities.
type InputState struct {
	MicMuted                 bool     `json:"mic_muted"`
	MicMuteKnown             bool     `json:"mic_mute_known"`
	ButtonsAvailable         bool     `json:"buttons_available"`
	MicSwitchAvailable       bool     `json:"mic_switch_available"`
	MicSwitchConfirmedAbsent bool     `json:"mic_switch_confirmed_absent,omitempty"`
	SupportedButtons         []string `json:"supported_buttons,omitempty"`
}

// InputInfoController is an optional extension of InputController reporting
// structured input switch and button state.
type InputInfoController interface {
	InputController
	InputState() InputState
}

// SystemController exposes device identity and runtime metrics.
type SystemController interface {
	Info() SystemInfo
	Stats() (SystemStats, error)
}

// StationHAL unifies all hardware subsystems of one device model.
//
// Implementations must be safe for concurrent use. Close releases all
// hardware resources; after Close the behavior of other methods is
// unspecified.
type StationHAL interface {
	ID() string
	Platform() string
	Name() string
	Audio() AudioController
	LED() LedController
	Input() InputController
	Display() DisplayController
	System() SystemController
	Close() error
}
