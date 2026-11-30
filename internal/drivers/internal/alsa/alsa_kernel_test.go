package alsa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/OpenYAS/yass/internal/process"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/hal"
)

type fakeKernelMixer struct {
	mu       sync.Mutex
	vals     map[string]int64
	mins     map[string]int64
	maxs     map[string]int64
	closed   bool
	setCalls []string
}

func newFakeKernelMixer() *fakeKernelMixer {
	return &fakeKernelMixer{
		vals: make(map[string]int64),
		mins: make(map[string]int64),
		maxs: make(map[string]int64),
	}
}

func (m *fakeKernelMixer) HasControl(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.vals[name]
	return ok
}

func (m *fakeKernelMixer) GetVolumePercent(controls []string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(controls) == 0 {
		return 0, hal.ErrUnsupported
	}
	v, ok := m.vals[controls[0]]
	if !ok {
		return 0, hal.ErrUnavailable
	}
	return rawToPercent(v, m.mins[controls[0]], m.maxs[controls[0]]), nil
}

func (m *fakeKernelMixer) SetVolumePercent(controls []string, percent int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range controls {
		if _, ok := m.vals[c]; !ok {
			return hal.ErrUnavailable
		}
		m.vals[c] = percentToRaw(percent, m.mins[c], m.maxs[c])
		m.setCalls = append(m.setCalls, fmt.Sprintf("%s=%d", c, m.vals[c]))
	}
	return nil
}

func (m *fakeKernelMixer) GetMuted(controls []string, inverted bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mutedCount, unmutedCount := 0, 0
	for _, c := range controls {
		v, ok := m.vals[c]
		if !ok {
			return false, hal.ErrUnavailable
		}
		muted := v == 0
		if inverted {
			muted = v != 0
		}
		if muted {
			mutedCount++
		} else {
			unmutedCount++
		}
	}
	if mutedCount > 0 && unmutedCount > 0 {
		return false, fmt.Errorf("%w: %d of %d controls muted", hal.ErrMutePartial, mutedCount, len(controls))
	}
	return mutedCount == len(controls), nil
}

func (m *fakeKernelMixer) SetMuted(controls []string, inverted, muted bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	target := int64(0)
	if inverted {
		if muted {
			target = 1
		}
	} else if !muted {
		target = 1
	}
	for _, c := range controls {
		m.vals[c] = target
		m.setCalls = append(m.setCalls, fmt.Sprintf("%s=%d", c, target))
	}
	return nil
}

func (m *fakeKernelMixer) GetInt(name string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.vals[name]
	if !ok {
		return 0, hal.ErrUnavailable
	}
	return v, nil
}

func (m *fakeKernelMixer) SetInt(name string, val int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vals[name] = val
	m.setCalls = append(m.setCalls, fmt.Sprintf("%s=%d", name, val))
	return nil
}

func (m *fakeKernelMixer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func TestMultiControlMute_OrionAmps(t *testing.T) {
	states := map[string]bool{
		"fr1 Acm8625 AMP mute status": true,
		"fr2 Acm8625 AMP mute status": true,
		"wf Acm8625 AMP mute status":  true,
	}
	var calls []string
	a := New(Config{
		PlaybackDevice: "default",
		MuteControls: []string{
			"fr1 Acm8625 AMP mute status",
			"fr2 Acm8625 AMP mute status",
			"wf Acm8625 AMP mute status",
		},
		MuteInverted:   true,
		ProcessFactory: &playbackRecorder{},
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "get" {
				if states[args[1]] {
					return []byte("Simple mixer control...\n  Mono: [on]"), nil
				}
				return []byte("Simple mixer control...\n  Mono: [off]"), nil
			}
			if len(args) >= 3 && args[0] == "sset" {
				calls = append(calls, args[1]+"="+args[2])
				states[args[1]] = args[2] == "on"
				return nil, nil
			}
			return nil, fmt.Errorf("unexpected amixer %v", args)
		},
	}, log.New(io.Discard, "", 0))
	defer a.Close()

	if !a.MuteAvailable() {
		t.Fatal("MuteAvailable must be true with MuteControls")
	}
	muted, err := a.IsMuted()
	if err != nil || !muted {
		t.Fatalf("expected all 3 amps muted, got muted=%v err=%v", muted, err)
	}
	if err := a.SetMuted(false); err != nil {
		t.Fatalf("SetMuted(false): %v", err)
	}
	muted, err = a.IsMuted()
	if err != nil || muted {
		t.Fatalf("expected all 3 amps unmuted, got muted=%v err=%v", muted, err)
	}
	joined := strings.Join(calls, ",")
	for _, want := range []string{
		"fr1 Acm8625 AMP mute status=off",
		"fr2 Acm8625 AMP mute status=off",
		"wf Acm8625 AMP mute status=off",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
}

func TestKernelMixerAndSoftwareFallback(t *testing.T) {
	// 1. Wrong card / missing controls falls back to SoftwareMixer and ErrUnsupported mute.
	wrongCard := newFakeKernelMixer()
	wrongCard.vals["Master"] = 50
	aFallback := New(Config{
		SoftwareMixer:        true,
		KernelControlPath:    "/dev/snd/controlC0",
		KernelVolumeControls: []string{"Woofer Master Playback Volume"},
		KernelMuteControls:   []string{"Woofer Master Playback Switch"},
		KernelMixerFactory:   func(string) (KernelMixer, error) { return wrongCard, nil },
		ProcessFactory:       &playbackRecorder{},
	}, log.New(io.Discard, "", 0))
	defer aFallback.Close()

	if aFallback.MuteAvailable() {
		t.Fatal("MuteAvailable must be false when expected control is absent")
	}
	if err := aFallback.SetMuted(true); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("SetMuted without control: got %v, want ErrUnsupported", err)
	}
	if err := aFallback.SetVolume(77); err != nil {
		t.Fatalf("software fallback SetVolume: %v", err)
	}
	if v, err := aFallback.Volume(); err != nil || v != 77 {
		t.Fatalf("software fallback Volume: got %d err=%v", v, err)
	}
	if !wrongCard.closed {
		t.Fatal("mismatched kernel card must be closed promptly")
	}

	// 2. Valid Max card controls hardware Woofer/Tweeters volume, mute & STBY, and skips double software gain.
	km := newFakeKernelMixer()
	km.vals["Woofer Master Playback Volume"] = 128
	km.mins["Woofer Master Playback Volume"] = 0
	km.maxs["Woofer Master Playback Volume"] = 255
	km.vals["Tweeters Master Playback Volume"] = 128
	km.mins["Tweeters Master Playback Volume"] = 0
	km.maxs["Tweeters Master Playback Volume"] = 255
	km.vals["Woofer Master Playback Switch"] = 1
	km.vals["Tweeters Master Playback Switch"] = 1
	km.vals["Woofer STBY Switch"] = 1
	km.vals["Tweeters STBY Switch"] = 1

	rec := &playbackRecorder{}
	aHW := New(Config{
		SoftwareMixer:        true, // fallback only; must not attenuate again when HW mixer is live
		DefaultCh:            2,
		KernelControlPath:    "/dev/snd/controlC0",
		KernelVolumeControls: []string{"Woofer Master Playback Volume", "Tweeters Master Playback Volume"},
		KernelMuteControls:   []string{"Woofer Master Playback Switch", "Tweeters Master Playback Switch"},
		KernelUnmuteControls: []KernelControlValue{
			{Control: "Woofer STBY Switch", Value: 0},
			{Control: "Tweeters STBY Switch", Value: 0},
		},
		KernelMixerFactory: func(string) (KernelMixer, error) { return km, nil },
		ProcessFactory:     rec,
	}, log.New(io.Discard, "", 0))

	if !aHW.MuteAvailable() {
		t.Fatal("expected MuteAvailable true with Max kernel controls")
	}
	if err := aHW.SetVolume(25); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	if v, err := aHW.Volume(); err != nil || v != 25 {
		t.Fatalf("Volume: got %d err=%v", v, err)
	}
	// PlayStream must send full-scale PCM (no double software attenuation) and wake STBY switches.
	rawPCM := []byte{0x00, 0x40, 0x00, 0xc0}
	if err := aHW.PlayStream(context.Background(), rawPCM, "audio/x-pcm;rate=48000;channels=1"); err != nil {
		t.Fatalf("PlayStream: %v", err)
	}
	if !bytes.Equal(rec.data, rawPCM) {
		t.Fatalf("expected unattenuated PCM with live hardware mixer, got %x vs %x", rec.data, rawPCM)
	}
	if km.vals["Woofer STBY Switch"] != 0 || km.vals["Tweeters STBY Switch"] != 0 {
		t.Fatalf("STBY switches not woken: woofer=%d tweeters=%d", km.vals["Woofer STBY Switch"], km.vals["Tweeters STBY Switch"])
	}
	if err := aHW.SetMuted(true); err != nil {
		t.Fatalf("SetMuted(true): %v", err)
	}
	if m, err := aHW.IsMuted(); err != nil || !m {
		t.Fatalf("IsMuted after SetMuted(true): m=%v err=%v", m, err)
	}
	if err := aHW.Close(); err != nil {
		t.Fatal(err)
	}
	if !km.closed {
		t.Fatal("Audio.Close must close kernel mixer")
	}
}

func TestDirectCapture_EBUSYAndTracking(t *testing.T) {
	busyErr := fmt.Errorf("/dev/snd/pcmC0D1c: %w", hal.ErrBusy)
	a := New(Config{
		DirectCapturePath:     "/dev/snd/pcmC0D1c",
		DirectAECPath:         "/dev/snd/pcmC0D1c",
		CaptureRate:           48000,
		CaptureChannels:       16,
		CaptureOutputRate:     16000,
		CaptureOutputChannels: 1,
		CaptureTransform:      DecimateTo16kMono(48000, 16, []int{0, 1, 2, 3, 4, 5, 6}),
		RawStreamInfo:         hal.AudioStreamInfo{SampleRate: 48000, Channels: 7, Format: "S16_LE", Layout: hal.LayoutMics7Ch},
		AECRate:               48000,
		AECChannels:           16,
		AECStreamInfo:         hal.AudioStreamInfo{SampleRate: 48000, Channels: 16, Format: "S16_LE", Layout: hal.LayoutMics7Ref4Raw16Ch},
		DirectCaptureOpener: func(context.Context, DirectPCMConfig) (io.ReadCloser, error) {
			return nil, busyErr
		},
	}, log.New(io.Discard, "", 0))
	defer a.Close()

	if !a.CaptureAvailable() || !a.AECRuntimeAvailable() {
		t.Fatal("direct capture hooks must report available")
	}
	_, err := a.StartCapture(context.Background(), 16000, 1)
	if !errors.Is(err, hal.ErrBusy) {
		t.Fatalf("expected hal.ErrBusy from direct capture, got %v", err)
	}
	_, _, err = a.StartAECCapture(context.Background())
	if !errors.Is(err, hal.ErrBusy) {
		t.Fatalf("expected hal.ErrBusy from direct AEC capture, got %v", err)
	}
	// Verify compiled unused imports didn't linger.
	var _ = audio.ChimeActivation
	var _ process.Factory
}

func TestAudioMultiAmpMutePartialErrorAndKernelUnmuteError(t *testing.T) {
	errAmp := errors.New("amp2 i2c nack")
	var attempted []string
	a := New(Config{
		PlaybackDevice: "default",
		MuteControls: []string{
			"fr1 Acm8625 AMP mute status",
			"fr2 Acm8625 AMP mute status",
			"wf Acm8625 AMP mute status",
		},
		MuteInverted:   true,
		ProcessFactory: &playbackRecorder{},
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 3 && args[0] == "sset" {
				attempted = append(attempted, args[1])
				if args[1] == "fr2 Acm8625 AMP mute status" {
					return nil, errAmp
				}
				return nil, nil
			}
			return nil, fmt.Errorf("unexpected amixer %v", args)
		},
	}, log.New(io.Discard, "", 0))
	defer a.Close()

	err := a.SetMuted(false)
	if !errors.Is(err, errAmp) {
		t.Fatalf("expected joined error wrapping %v, got %v", errAmp, err)
	}
	if len(attempted) != 3 {
		t.Fatalf("expected all 3 amp controls attempted despite error, got %v", attempted)
	}

	km := newFakeKernelMixer()
	km.vals["Woofer Master Playback Switch"] = 0
	km.vals["Woofer STBY Switch"] = 1
	errSTBY := errors.New("stby write denied")
	stbyMixer := &failingIntKernelMixer{fakeKernelMixer: km, failInt: "Woofer STBY Switch", err: errSTBY}
	aK := New(Config{
		KernelControlPath:  "/dev/snd/controlC0",
		KernelMuteControls: []string{"Woofer Master Playback Switch"},
		KernelUnmuteControls: []KernelControlValue{
			{Control: "Woofer STBY Switch", Value: 0},
		},
		KernelMixerFactory: func(string) (KernelMixer, error) { return stbyMixer, nil },
		ProcessFactory:     &playbackRecorder{},
	}, log.New(io.Discard, "", 0))
	defer aK.Close()

	if err := aK.SetMuted(false); !errors.Is(err, errSTBY) {
		t.Fatalf("expected KernelUnmuteControls error %v, got %v", errSTBY, err)
	}
}

type failingIntKernelMixer struct {
	*fakeKernelMixer
	failInt string
	err     error
}

func (f *failingIntKernelMixer) SetInt(name string, val int64) error {
	if name == f.failInt {
		return f.err
	}
	return f.fakeKernelMixer.SetInt(name, val)
}

type mockDirectPCMWriter struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	drained  bool
	closed   bool
	cfg      DirectPCMConfig
	writeErr error
}

func (m *mockDirectPCMWriter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return 0, io.ErrClosedPipe
	}
	if m.writeErr != nil {
		return 0, m.writeErr
	}
	return m.buf.Write(p)
}

func (m *mockDirectPCMWriter) Drain() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drained = true
	return nil
}

func (m *mockDirectPCMWriter) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	return nil
}

func (m *mockDirectPCMWriter) state() (drained, closed bool, cfg DirectPCMConfig, payload []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drained, m.closed, m.cfg, append([]byte(nil), m.buf.Bytes()...)
}

func TestDirectPlayback_StreamReaderBusyAndAudioState(t *testing.T) {
	km := newFakeKernelMixer()
	km.vals["Master Playback Volume"] = 80
	km.mins["Master Playback Volume"] = 0
	km.maxs["Master Playback Volume"] = 100
	km.vals["Master Playback Switch"] = 1

	var lastW *mockDirectPCMWriter
	a := New(Config{
		DirectPlaybackPath:         "/dev/snd/pcmC0D0p",
		DirectPlaybackPeriodFrames: 512,
		DirectPlaybackPeriods:      4,
		DefaultRate:                48000,
		DefaultCh:                  2,
		DuplicateMono:              true,
		KernelControlPath:          "/dev/snd/controlC0",
		KernelVolumeControls:       []string{"Master Playback Volume"},
		KernelMuteControls:         []string{"Master Playback Switch"},
		KernelMixerFactory:         func(string) (KernelMixer, error) { return km, nil },
		DirectPlaybackOpener: func(_ context.Context, cfg DirectPCMConfig) (io.WriteCloser, error) {
			w := &mockDirectPCMWriter{cfg: cfg}
			lastW = w
			return w, nil
		},
	}, log.New(io.Discard, "", 0))
	defer a.Close()

	if !a.PlaybackAvailable() {
		t.Fatal("PlaybackAvailable must be true with DirectPlaybackOpener")
	}
	fmts := a.AudioFormats()
	if !fmts.PlaybackAvailable || fmts.PlaybackRate != 48000 || fmts.PlaybackChannels != 2 {
		t.Fatalf("unexpected AudioFormats: %+v", fmts)
	}

	// 1. WAV payload via PlayStream should unwrap header & duplicate mono->stereo.
	rawMono := []byte{0x10, 0x00, 0x20, 0x00}
	wav, err := audio.WrapWAV(rawMono, 24000, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.PlayStream(context.Background(), wav, "audio/wav"); err != nil {
		t.Fatalf("PlayStream WAV direct: %v", err)
	}
	if lastW == nil {
		t.Fatal("expected writer to be opened")
	}
	drained, closed, cfg, gotBytes := lastW.state()
	if !drained || !closed {
		t.Fatalf("expected writer drained & closed: drained=%v closed=%v", drained, closed)
	}
	if cfg.Rate != 24000 || cfg.Channels != 2 {
		t.Fatalf("unexpected direct config: %+v", cfg)
	}
	wantStereo := audio.MonoToStereo(rawMono)
	if !bytes.Equal(gotBytes, wantStereo) {
		t.Fatalf("direct WAV payload = %x, want %x", gotBytes, wantStereo)
	}

	// 2. Streaming WAV via PlayReader strips header without buffering entire stream.
	wavStream, err := audio.WrapWAV(rawMono, 48000, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.PlayReader(context.Background(), bytes.NewReader(wavStream), "audio/x-wav"); err != nil {
		t.Fatalf("PlayReader WAV direct: %v", err)
	}
	_, _, cfg2, gotBytes2 := lastW.state()
	if cfg2.Rate != 48000 || cfg2.Channels != 2 || !bytes.Equal(gotBytes2, wantStereo) {
		t.Fatalf("unexpected PlayReader direct output: cfg=%+v data=%x", cfg2, gotBytes2)
	}

	// 3. AudioState reports live volume & mute state from KernelMixer.
	if err := a.SetMuted(true); err != nil {
		t.Fatal(err)
	}
	st := a.AudioState()
	if !st.PlaybackAvailable || !st.VolumeKnown || st.Volume != 80 || !st.MuteKnown || !st.Muted || st.SoftwareMixerActive {
		t.Fatalf("unexpected AudioState: %+v", st)
	}

	// 4. DirectPlaybackOpener -EBUSY propagates hal.ErrBusy cleanly.
	aBusy := New(Config{
		DirectPlaybackPath: "/dev/snd/pcmC0D0p",
		DefaultRate:        48000,
		DefaultCh:          2,
		DirectPlaybackOpener: func(context.Context, DirectPCMConfig) (io.WriteCloser, error) {
			return nil, fmt.Errorf("/dev/snd/pcmC0D0p: %w", hal.ErrBusy)
		},
	}, log.New(io.Discard, "", 0))
	defer aBusy.Close()
	if err := aBusy.PlayStream(context.Background(), []byte{1, 0, 2, 0}, "audio/x-pcm;rate=48000;channels=2"); !errors.Is(err, hal.ErrBusy) {
		t.Fatalf("expected hal.ErrBusy, got %v", err)
	}
}

func TestKernelMute_MultiAmpPartialAndMismatch(t *testing.T) {
	km := newFakeKernelMixer()
	km.vals["Woofer Master Playback Switch"] = 1   // unmuted
	km.vals["Tweeters Master Playback Switch"] = 0 // muted

	a := New(Config{
		KernelControlPath:  "/dev/snd/controlC0",
		KernelMuteControls: []string{"Woofer Master Playback Switch", "Tweeters Master Playback Switch"},
		KernelMixerFactory: func(string) (KernelMixer, error) { return km, nil },
	}, log.New(io.Discard, "", 0))
	defer a.Close()

	if _, err := a.IsMuted(); !errors.Is(err, hal.ErrMutePartial) {
		t.Fatalf("expected hal.ErrMutePartial on disagreeing amps, got %v", err)
	}
	if ms := a.MuteStatus(); ms.Known || ms.Mode != hal.MuteModePartial {
		t.Fatalf("expected MuteModePartial, got %+v", ms)
	}

	// Simulate kernel control silently ignoring writes on Woofer switch.
	stuckKM := &stuckMuteKernelMixer{
		fakeKernelMixer: newFakeKernelMixer(),
		stuck:           map[string]bool{"Woofer Master Playback Switch": true},
	}
	stuckKM.vals["Woofer Master Playback Switch"] = 1
	stuckKM.vals["Tweeters Master Playback Switch"] = 1

	aStuck := New(Config{
		KernelControlPath:  "/dev/snd/controlC0",
		KernelMuteControls: []string{"Woofer Master Playback Switch", "Tweeters Master Playback Switch"},
		KernelMixerFactory: func(string) (KernelMixer, error) { return stuckKM, nil },
	}, log.New(io.Discard, "", 0))
	defer aStuck.Close()

	if err := aStuck.SetMuted(true); !errors.Is(err, hal.ErrMutePartial) || !errors.Is(err, hal.ErrMuteUnverified) {
		t.Fatalf("expected partial/unverified mute error when one kernel amp ignored write, got %v", err)
	}
}

type stuckMuteKernelMixer struct {
	*fakeKernelMixer
	stuck map[string]bool
}

func (m *stuckMuteKernelMixer) SetMuted(controls []string, inverted, muted bool) error {
	if m.stuck == nil {
		m.stuck = make(map[string]bool)
	}
	filtered := make([]string, 0, len(controls))
	for _, c := range controls {
		if !m.stuck[c] {
			filtered = append(filtered, c)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return m.fakeKernelMixer.SetMuted(filtered, inverted, muted)
}
