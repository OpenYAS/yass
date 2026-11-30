package hal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/OpenYAS/yass/pkg/led"
)

// MockStationHAL is an in-memory StationHAL for development, tests and
// examples without physical hardware. All controllers keep their state so
// tests can assert what an application did to the "hardware".
type MockStationHAL struct {
	id       string
	platform string
	name     string
	audio    *MockAudioController
	led      *MockLedController
	input    *MockInputController
	display  *MockDisplayController
	sys      *MockSystemController
	closed   bool
	mu       sync.Mutex
}

// NewMockStationHAL creates a test HAL without any dependency on physical
// hardware. Empty arguments are replaced with sensible defaults.
func NewMockStationHAL(id, platformName, name string) *MockStationHAL {
	if id == "" {
		id = "mock-station"
	}
	if platformName == "" {
		platformName = "generic"
	}
	if name == "" {
		name = "Mock Station"
	}

	inputCh := make(chan InputEvent, 32)
	return &MockStationHAL{
		id:       id,
		platform: platformName,
		name:     name,
		audio: &MockAudioController{
			vol: 50,
		},
		led: &MockLedController{},
		input: &MockInputController{
			events: inputCh,
		},
		display: &MockDisplayController{
			available: true,
		},
		sys: &MockSystemController{
			info: SystemInfo{
				ID:       id,
				Platform: platformName,
				Name:     name,
				Model:    "mock",
				Version:  "1.0.0",
				Features: []string{"audio", "led", "input", "display"},
			},
			stats: SystemStats{
				UptimeSec:  1000,
				LoadAvg1:   0.1,
				LoadAvg5:   0.2,
				LoadAvg15:  0.3,
				MemTotalKB: 1024 * 1024,
				MemAvailKB: 512 * 1024,
				CPUArch:    "amd64",
				NumCPU:     4,
				OS:         "linux",
			},
		},
	}
}

func (m *MockStationHAL) ID() string                 { return m.id }
func (m *MockStationHAL) Platform() string           { return m.platform }
func (m *MockStationHAL) Name() string               { return m.name }
func (m *MockStationHAL) Audio() AudioController     { return m.audio }
func (m *MockStationHAL) LED() LedController         { return m.led }
func (m *MockStationHAL) Input() InputController     { return m.input }
func (m *MockStationHAL) Display() DisplayController { return m.display }
func (m *MockStationHAL) System() SystemController   { return m.sys }

func (m *MockStationHAL) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.input.Close()
	return nil
}

// IsClosed reports whether Close has been called.
func (m *MockStationHAL) IsClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// MockAudioController is a fully in-memory audio controller.
type MockAudioController struct {
	mu               sync.Mutex
	vol              int
	muted            bool
	lastPlayed       []byte
	lastFormat       string
	lastChime        string
	playErr          error
	setVolErr        error
	failSetVolAfter  int
	setVolCalls      int
	captureReader    io.ReadCloser
	aecCaptureReader io.ReadCloser

	// Microphone gain state: fully observable in the mock, range mirrors
	// Station Lite (0..48).
	micGain    int
	micGainSet bool
	micGainErr error
	micGainRng [2]int
}

func (a *MockAudioController) SetMicrophoneGain(_ context.Context, gain int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.micGainErr != nil {
		return a.micGainErr
	}
	lo, hi := a.micGainRng[0], a.micGainRng[1]
	if hi == 0 {
		lo, hi = 0, 48
	}
	if gain < lo || gain > hi {
		return fmt.Errorf("microphone gain %d out of range [%d..%d]", gain, lo, hi)
	}
	a.micGain = gain
	a.micGainSet = true
	return nil
}

func (a *MockAudioController) GetMicrophoneGain(_ context.Context) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.micGainSet {
		return 0, errors.New("microphone gain not observed in this session")
	}
	return a.micGain, nil
}

func (a *MockAudioController) MicrophoneGainRange() (int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.micGainRng[1] == 0 {
		return 0, 48
	}
	return a.micGainRng[0], a.micGainRng[1]
}

func (a *MockAudioController) MicrophoneGainState(_ context.Context) (MicGainStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	lo, hi := a.micGainRng[0], a.micGainRng[1]
	if hi == 0 {
		lo, hi = 0, 48
	}
	if a.micGainErr != nil {
		return MicGainStatus{
			Min: lo, Max: hi, Source: MicGainUnknown, Supported: true, Available: false,
		}, a.micGainErr
	}
	if !a.micGainSet {
		return MicGainStatus{
			Min: lo, Max: hi, Source: MicGainUnknown, Supported: true, Available: true,
		}, errors.New("microphone gain not observed in this session")
	}
	return MicGainStatus{
		Min: lo, Max: hi, Gain: a.micGain, Source: MicGainHardware, Supported: true, Available: true,
	}, nil
}

// SetMicrophoneGainError injects a hardware failure for gain tests.
func (a *MockAudioController) SetMicrophoneGainError(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.micGainErr = err
}

func (a *MockAudioController) SetCaptureReader(r io.ReadCloser) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.captureReader = r
}

func (a *MockAudioController) SetSetVolumeError(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.setVolErr = err
}

func (a *MockAudioController) SetFailSetVolumeAfter(n int, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failSetVolAfter = n
	a.setVolErr = err
}

func (a *MockAudioController) SetPlayStreamError(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.playErr = err
}

func (a *MockAudioController) SetAECCaptureReader(r io.ReadCloser) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.aecCaptureReader = r
}

func (a *MockAudioController) Volume() (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.vol, nil
}

func (a *MockAudioController) AudioFormats() AudioFormatCapabilities {
	raw := a.NativeStreamInfo()
	return AudioFormatCapabilities{
		PlaybackAvailable: true,
		PlaybackRate:      48000,
		PlaybackChannels:  2,
		PlaybackFormat:    "S16_LE",
		CaptureAvailable:  true,
		CaptureRate:       16000,
		CaptureChannels:   1,
		CaptureFormat:     "S16_LE",
		MuteAvailable:     true,
		MicGainAvailable:  true,
		Multichannel:      true,
		AECReference:      a.AECReferenceAvailable(),
		RawStreamInfo:     &raw,
	}
}

func (a *MockAudioController) SetVolume(v int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.setVolCalls++
	if a.failSetVolAfter > 0 && a.setVolCalls > a.failSetVolAfter {
		if a.setVolErr != nil {
			return a.setVolErr
		}
		return errors.New("volume set error")
	}
	if a.setVolErr != nil && a.failSetVolAfter == 0 {
		return a.setVolErr
	}
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	a.vol = v
	return nil
}

// MuteAvailable reports true on the mock audio controller without probing.
func (a *MockAudioController) MuteAvailable() bool { return true }

func (a *MockAudioController) IsMuted() (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.muted, nil
}

func (a *MockAudioController) SetMuted(m bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.muted = m
	return nil
}

func (a *MockAudioController) PlayStream(_ context.Context, pcmData []byte, format string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.playErr != nil {
		return a.playErr
	}
	a.lastPlayed = pcmData
	a.lastFormat = format
	return nil
}

func (a *MockAudioController) PlayReader(ctx context.Context, r io.Reader, format string) error {
	a.mu.Lock()
	if a.playErr != nil {
		err := a.playErr
		a.mu.Unlock()
		return err
	}
	a.mu.Unlock()

	data, err := io.ReadAll(io.LimitReader(r, 10*1024*1024))
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastPlayed = data
	a.lastFormat = format
	return nil
}

func (a *MockAudioController) StopPlayback() error {
	return nil
}

func (a *MockAudioController) PlayChime(_ context.Context, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastChime = name
	return nil
}

func (a *MockAudioController) StartCapture(_ context.Context, _, _ int) (io.ReadCloser, error) {
	a.mu.Lock()
	r := a.captureReader
	a.mu.Unlock()
	if r != nil {
		return r, nil
	}
	return io.NopCloser(emptyReader{}), nil
}

func (a *MockAudioController) NativeStreamInfo() AudioStreamInfo {
	return AudioStreamInfo{
		SampleRate: 48000,
		Channels:   4,
		Format:     "S16_LE",
		Layout:     LayoutMics4Ch,
	}
}

func (a *MockAudioController) StartRawCapture(_ context.Context) (io.ReadCloser, AudioStreamInfo, error) {
	return io.NopCloser(emptyReader{}), a.NativeStreamInfo(), nil
}

func (a *MockAudioController) AECReferenceAvailable() bool {
	return true
}

func (a *MockAudioController) StartAECCapture(_ context.Context) (io.ReadCloser, AudioStreamInfo, error) {
	info := AudioStreamInfo{
		SampleRate: 48000,
		Channels:   6,
		Format:     "S16_LE",
		Layout:     LayoutMicsLoopback6Ch,
	}
	a.mu.Lock()
	r := a.aecCaptureReader
	a.mu.Unlock()
	if r != nil {
		return r, info, nil
	}
	return io.NopCloser(emptyReader{}), info, nil
}

func (a *MockAudioController) CaptureAvailable() bool  { return true }
func (a *MockAudioController) PlaybackAvailable() bool { return true }

// AudioState reports the current live state of the mock audio controller.
func (a *MockAudioController) MuteStatus() MuteState {
	a.mu.Lock()
	muted := a.muted
	a.mu.Unlock()
	return MuteState{
		Muted:    muted,
		Known:    true,
		Hardware: true,
		Mode:     MuteModeHardware,
	}
}

func (a *MockAudioController) AudioState() AudioState {
	a.mu.Lock()
	vol := a.vol
	muted := a.muted
	a.mu.Unlock()
	return AudioState{
		PlaybackAvailable:     true,
		Playing:               false,
		CaptureAvailable:      true,
		ActiveCaptures:        0,
		Volume:                vol,
		VolumeKnown:           true,
		Muted:                 muted,
		MuteKnown:             true,
		MuteAvailable:         true,
		HardwareMuteAvailable: true,
		MuteMode:              MuteModeHardware,
		SoftwareMixerActive:   false,
		MixerTopologyKnown:    true,
		SharedOutputMixer:     true,
	}
}

// LastPlayed returns the payload passed to the most recent PlayStream call.
func (a *MockAudioController) LastPlayed() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastPlayed
}

// LastChime returns the name passed to the most recent PlayChime call.
func (a *MockAudioController) LastChime() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastChime
}

type emptyReader struct{}

func (emptyReader) Read(p []byte) (int, error) { return 0, io.EOF }

// MockLedController is an in-memory LED controller recording every write.
type MockLedController struct {
	mu        sync.Mutex
	r, g, b   uint8
	pixels    [][3]uint8
	state     string
	pattern   string
	patternOn bool
}

func (l *MockLedController) LEDCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pixels) == 0 {
		return 3
	}
	return len(l.pixels)
}

func (l *MockLedController) SetPixelRGB(index int, r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pixels) == 0 {
		l.pixels = make([][3]uint8, 3)
	}
	if index < 0 || index >= len(l.pixels) {
		return fmt.Errorf("led index %d out of bounds (0..%d)", index, len(l.pixels)-1)
	}
	l.pixels[index] = [3]uint8{r, g, b}
	l.state = ""
	return nil
}

func (l *MockLedController) SetAllRGB(colors [][3]uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.pixels) == 0 {
		l.pixels = make([][3]uint8, 3)
	}
	if len(colors) != len(l.pixels) {
		return fmt.Errorf("SetAllRGB: expected %d colors, got %d", len(l.pixels), len(colors))
	}
	for i := 0; i < len(colors); i++ {
		l.pixels[i] = colors[i]
	}
	l.state = ""
	return nil
}

func (l *MockLedController) GetPixelRGB(index int) (uint8, uint8, uint8) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index >= 0 && index < len(l.pixels) {
		p := l.pixels[index]
		return p[0], p[1], p[2]
	}
	return l.r, l.g, l.b
}

func (l *MockLedController) SetRGB(r, g, b uint8) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.r, l.g, l.b = r, g, b
	l.state = ""
	if len(l.pixels) == 0 {
		l.pixels = make([][3]uint8, 3)
	}
	for i := range l.pixels {
		l.pixels[i] = [3]uint8{r, g, b}
	}
	return nil
}

func (l *MockLedController) SetState(state string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state = state
	return nil
}

func (l *MockLedController) PlayPattern(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pattern = name
	l.patternOn = true
	return nil
}

// PlayPatternData validates the .led payload like a real driver would
// and records that an animation is active.
func (l *MockLedController) PlayPatternData(_ context.Context, data string) error {
	if _, err := led.ParsePattern(strings.NewReader(data)); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.patternOn = true
	return nil
}

func (l *MockLedController) Stop() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.patternOn = false
	l.r, l.g, l.b = 0, 0, 0
	l.state = "off"
	return nil
}

func (l *MockLedController) RGBAvailable() bool     { return true }
func (l *MockLedController) PatternAvailable() bool { return true }

// GetRGB returns the most recently written RGB color.
func (l *MockLedController) GetRGB() (uint8, uint8, uint8) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.r, l.g, l.b
}

// GetState returns the most recent named state, if any.
func (l *MockLedController) GetState() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state
}

// MockInputController delivers injected events to subscribers.
type MockInputController struct {
	mu              sync.Mutex
	events          chan InputEvent
	muted           bool
	muteUnknown     bool
	micSwitchAbsent bool
	closed          bool
}

func (i *MockInputController) Events() <-chan InputEvent {
	return i.events
}

func (i *MockInputController) IsMicMuted() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.muted
}

// MicMuteState reports the mock mic mute state and whether it is known.
func (i *MockInputController) MicMuteState() (bool, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.muted, !i.muteUnknown
}

// InputState reports the mock input state.
func (i *MockInputController) InputState() InputState {
	i.mu.Lock()
	defer i.mu.Unlock()
	return InputState{
		MicMuted:                 i.muted,
		MicMuteKnown:             !i.muteUnknown,
		ButtonsAvailable:         true,
		MicSwitchAvailable:       !i.micSwitchAbsent,
		MicSwitchConfirmedAbsent: i.micSwitchAbsent,
	}
}

// SetMicMuted changes the state reported by IsMicMuted.
func (i *MockInputController) SetMicMuted(m bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.muted = m
}

// SetMicMuteKnown controls whether MicMuteState reports known=true.
func (i *MockInputController) SetMicMuteKnown(known bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.muteUnknown = !known
}

// SetMicSwitchConfirmedAbsent configures whether InputState explicitly
// confirms the absence of a hardware mic mute switch (used in tests).
func (i *MockInputController) SetMicSwitchConfirmedAbsent(absent bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.micSwitchAbsent = absent
}

// Emit injects an event into the stream. Events are dropped when the
// buffer is full or the HAL is closed; Emit never blocks.
func (i *MockInputController) Emit(ev InputEvent) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.closed && i.events != nil {
		select {
		case i.events <- ev:
		default:
		}
	}
}

func (i *MockInputController) Close() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.closed {
		i.closed = true
		close(i.events)
	}
}

// MockDisplayController stores the last text written to the "display".
type MockDisplayController struct {
	mu        sync.Mutex
	text      string
	available bool
}

func (d *MockDisplayController) SetText(text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.text = text
	return nil
}

func (d *MockDisplayController) Clear() error {
	return d.SetText("")
}

func (d *MockDisplayController) IsAvailable() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.available
}

// DisplayInfo reports mock display metadata and geometry.
func (d *MockDisplayController) DisplayInfo() DisplayInfo {
	return DisplayInfo{
		Available: d.IsAvailable(),
		Kind:      "mock",
		Chars:     4,
	}
}

// GetText returns the most recently written text.
func (d *MockDisplayController) GetText() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.text
}

// MockSystemController returns fixed identity and stats.
type MockSystemController struct {
	mu    sync.Mutex
	info  SystemInfo
	stats SystemStats
}

func (s *MockSystemController) Info() SystemInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.info
}

func (s *MockSystemController) Stats() (SystemStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats, nil
}

// SetStats overrides the snapshot returned by Stats (used in IPC/platform tests).
func (s *MockSystemController) SetStats(stats SystemStats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats = stats
}
