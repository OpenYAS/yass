package alsa

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/OpenYAS/yass/internal/process"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/hal"
)

type playbackRecorder struct {
	data  []byte
	spec  process.Spec
	calls int
}
type completedProcess struct{}

func (completedProcess) Start() error { return nil }
func (completedProcess) Wait() error  { return nil }
func (r *playbackRecorder) New(_ context.Context, s process.Spec) process.Process {
	r.spec = s
	r.data, _ = io.ReadAll(s.Stdin)
	r.calls++
	return completedProcess{}
}

func TestSoftwareMixerPlaybackBytesAndChime(t *testing.T) {
	r := &playbackRecorder{}
	a := New(Config{SoftwareMixer: true, ProcessFactory: r, DefaultCh: 1, Chime: audio.ChimeActivation}, log.New(io.Discard, "", 0))
	src := []byte{0x00, 0x80, 0xff, 0x7f}
	original := append([]byte(nil), src...)
	for _, volume := range []int{0, 50, 100} {
		if err := a.SetVolume(volume); err != nil {
			t.Fatal(err)
		}
		if err := a.PlayStream(context.Background(), src, "audio/x-pcm;rate=16000;channels=1"); err != nil {
			t.Fatal(err)
		}
		want, _ := audio.ScaleS16LE(src, volume)
		if r.spec.Name != "aplay" || !bytes.Equal(r.data, want) {
			t.Fatalf("volume=%d command=%s bytes=%x want=%x", volume, r.spec.Name, r.data, want)
		}
		if !bytes.Equal(src, original) {
			t.Fatal("mutated caller")
		}
	}
	a.SetVolume(25)
	if err := a.PlayChime(context.Background(), "activation"); err != nil {
		t.Fatal(err)
	}
	want, _ := audio.ScaleS16LE(audio.GenerateChime(audio.ChimeActivation), 25)
	if !bytes.Equal(r.data, want) {
		t.Fatal("chime bypassed software gain")
	}
}

func playbackWAV() []byte {
	b := make([]byte, 48)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], 40)
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 32000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], 4)
	copy(b[44:], []byte{0, 0x80, 0xff, 0x7f})
	return b
}
func TestSoftwareMixerWAVCommand(t *testing.T) {
	r := &playbackRecorder{}
	a := New(Config{SoftwareMixer: true, ProcessFactory: r}, log.New(io.Discard, "", 0))
	src := playbackWAV()
	want, _, _ := audio.ScaleWAV(src, 50)
	if err := a.PlayStream(context.Background(), src, "ignored for WAV"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.data, want) || !reflect.DeepEqual(r.spec.Args, []string{"-D", "default", "-q"}) {
		t.Fatalf("WAV command got %v %x", r.spec.Args, r.data)
	}
	binary.LittleEndian.PutUint16(src[20:], 3)
	if err := a.PlayStream(context.Background(), src, ""); err == nil {
		t.Fatal("unsupported WAV accepted")
	}
	if r.calls != 1 {
		t.Fatal("command launched for unsupported WAV")
	}
}

func TestFixedCaptureFormats(t *testing.T) {
	t.Setenv("PATH", "") // A regression must not launch a host arecord.
	for _, tc := range []struct {
		name                         string
		inRate, inCh, outRate, outCh int
		transformed                  bool
	}{
		{"lite", 48000, 8, 16000, 1, true}, {"plum", 48000, 8, 48000, 8, false}, {"orion", 96000, 13, 96000, 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{CaptureDevice: "injected", CaptureRate: tc.inRate, CaptureChannels: tc.inCh, CaptureOutputRate: tc.outRate, CaptureOutputChannels: tc.outCh}
			if tc.transformed {
				cfg.CaptureTransform = ChannelPicker(tc.inCh, []int{0})
			} // Only format policy is under test.
			a := New(cfg, log.New(io.Discard, "", 0))
			for _, request := range [][2]int{{0, 0}, {tc.outRate, tc.outCh}, {0, tc.outCh}, {tc.outRate, 0}} {
				rate, ch, err := a.captureFormat(request[0], request[1])
				if err != nil || rate != tc.inRate || ch != tc.inCh {
					t.Fatalf("request %v -> %d/%d %v", request, rate, ch, err)
				}
			}
			for _, request := range [][2]int{{44100, tc.outCh}, {tc.outRate, 2}} {
				_, err := a.StartCapture(context.Background(), request[0], request[1])
				if err == nil || !strings.Contains(err.Error(), "incompatible capture request") {
					t.Fatalf("must reject before start: %v", err)
				}
			}
		})
	}
	a := New(Config{CaptureDevice: "injected", CaptureTransform: ChannelPicker(2, []int{0})}, nil)
	if _, _, err := a.captureFormat(0, 0); err == nil {
		t.Fatal("unknown transform format accepted")
	}
}

type fakeCloser struct {
	io.Reader
	closed bool
}

func (f *fakeCloser) Close() error {
	f.closed = true
	return nil
}

func TestAudioClose_TerminatesCaptureSessions(t *testing.T) {
	a := New(Config{CaptureDevice: "injected", CaptureRate: 16000, CaptureChannels: 1}, log.New(io.Discard, "", 0))

	// Register a simulated session directly into captures
	fc := &fakeCloser{Reader: strings.NewReader("audio")}
	ctx, cancel := context.WithCancel(context.Background())
	sess := &captureSession{closer: fc, cancel: cancel}

	a.mu.Lock()
	a.captures[sess] = struct{}{}
	a.mu.Unlock()

	if err := a.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	if !fc.closed {
		t.Fatal("capture session closer was not closed by Audio.Close()")
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("capture session context was not canceled by Audio.Close()")
	}

	// Re-close is idempotent
	if err := a.Close(); err != nil {
		t.Fatalf("Second Close error: %v", err)
	}

	// Subsequent StartCapture returns hal.ErrUnavailable
	if _, err := a.StartCapture(context.Background(), 16000, 1); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("expected hal.ErrUnavailable, got %v", err)
	}
}

func TestWAVDurationCalculation(t *testing.T) {
	// 1 second of 44.1kHz 16-bit stereo WAV = 44100 * 2 * 2 = 176400 bytes data
	dataSize := 176400
	wav := make([]byte, 44+dataSize)
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(36+dataSize))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)      // PCM
	binary.LittleEndian.PutUint16(wav[22:], 2)      // 2 channels
	binary.LittleEndian.PutUint32(wav[24:], 44100)  // 44100 Hz
	binary.LittleEndian.PutUint32(wav[28:], 176400) // byte rate
	binary.LittleEndian.PutUint16(wav[32:], 4)      // block align
	binary.LittleEndian.PutUint16(wav[34:], 16)     // 16 bits
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], uint32(dataSize))

	fmtInfo, totalData, dur, err := audio.ParseWAVHeader(wav)
	if err != nil {
		t.Fatalf("ParseWAVHeader error: %v", err)
	}
	if fmtInfo.SampleRate != 44100 || fmtInfo.Channels != 2 {
		t.Fatalf("unexpected format: %+v", fmtInfo)
	}
	if totalData != dataSize {
		t.Fatalf("expected data size %d, got %d", dataSize, totalData)
	}
	// Duration should be exactly 1 second
	if dur.Round(time.Millisecond) != time.Second {
		t.Fatalf("expected duration 1s, got %v", dur)
	}
}

func TestMultichannelAudio_NativeStreamInfoAndAEC(t *testing.T) {
	cfg := Config{
		CaptureDevice:      "hw:0,1",
		RawCaptureDevice:   "hw:0,1",
		RawCaptureRate:     48000,
		RawCaptureChannels: 8,
		RawStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   4,
			Format:     "S16_LE",
			Layout:     hal.LayoutMics4Ch,
		},
		AECDevice:   "multi_capture",
		AECRate:     48000,
		AECChannels: 6,
		AECStreamInfo: hal.AudioStreamInfo{
			SampleRate: 48000,
			Channels:   6,
			Format:     "S16_LE",
			Layout:     hal.LayoutMicsLoopback6Ch,
		},
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	// Verify MultichannelAudioController interface implementation
	var mc hal.MultichannelAudioController = a
	info := mc.NativeStreamInfo()
	if info.SampleRate != 48000 || info.Channels != 4 || info.Layout != hal.LayoutMics4Ch {
		t.Fatalf("unexpected stream info: %+v", info)
	}

	if !mc.AECReferenceAvailable() {
		t.Fatal("expected AEC to be available")
	}

	// Unconfigured AEC reports unavailable
	aNoAEC := New(Config{CaptureDevice: "hw:0,1"}, log.New(io.Discard, "", 0))
	if aNoAEC.AECReferenceAvailable() {
		t.Fatal("expected AEC to be unavailable when AECDevice is empty")
	}
	if _, _, err := aNoAEC.StartAECCapture(context.Background()); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected hal.ErrUnsupported, got %v", err)
	}

	// Closed Audio reports AEC unavailable
	aClosed := New(cfg, log.New(io.Discard, "", 0))
	_ = aClosed.Close()
	if aClosed.AECReferenceAvailable() {
		t.Fatal("expected closed audio to report AEC unavailable")
	}

	// Negative probe reports AEC runtime unavailable while AECReferenceAvailable remains true
	cfgProbe := cfg
	cfgProbe.AECProbe = func() bool { return false }
	aProbe := New(cfgProbe, log.New(io.Discard, "", 0))
	if aProbe.AECRuntimeAvailable() {
		t.Fatal("expected false probe to report AEC runtime unavailable")
	}
	if !aProbe.AECReferenceAvailable() {
		t.Fatal("expected AECReferenceAvailable to remain true (configured)")
	}
}

type blockingProcess struct {
	started chan struct{}
	ctx     context.Context
}

func (b *blockingProcess) Start() error {
	close(b.started)
	return nil
}

func (b *blockingProcess) Wait() error {
	<-b.ctx.Done()
	return b.ctx.Err()
}

type blockingProcessFactory struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
}

func (f *blockingProcessFactory) New(ctx context.Context, _ process.Spec) process.Process {
	f.mu.Lock()
	f.calls++
	st := f.started
	f.mu.Unlock()
	return &blockingProcess{started: st, ctx: ctx}
}

func TestAudioLifecycle_PlayStreamAfterCloseReturnsUnavailable(t *testing.T) {
	r := &playbackRecorder{}
	a := New(Config{PlaybackDevice: "default", ProcessFactory: r}, log.New(io.Discard, "", 0))

	if err := a.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	// Subsequent PlayStream must immediately return hal.ErrUnavailable and not start any process
	pcm := []byte{0x00, 0x01, 0x02, 0x03}
	err := a.PlayStream(context.Background(), pcm, "audio/x-pcm;rate=16000;channels=1")
	if !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("expected hal.ErrUnavailable, got %v", err)
	}
	if r.calls != 0 {
		t.Fatalf("expected 0 process calls after Close, got %d", r.calls)
	}

	// Subsequent SetVolume after Close returns hal.ErrUnavailable
	if err := a.SetVolume(50); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("expected hal.ErrUnavailable for SetVolume after Close, got %v", err)
	}

	// Subsequent SetMuted after Close returns hal.ErrUnavailable (when MuteControl configured)
	aMute := New(Config{PlaybackDevice: "default", MuteControl: "Master Playback Switch"}, log.New(io.Discard, "", 0))
	_ = aMute.Close()
	if err := aMute.SetMuted(true); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("expected hal.ErrUnavailable for SetMuted after Close, got %v", err)
	}
}

func TestAudioLifecycle_ConcurrentPlayStreamAndClose(t *testing.T) {
	started := make(chan struct{})
	factory := &blockingProcessFactory{started: started}
	a := New(Config{PlaybackDevice: "default", ProcessFactory: factory}, log.New(io.Discard, "", 0))

	pcm := []byte{0x00, 0x01, 0x02, 0x03}
	errCh := make(chan error, 1)

	// Start playback in background
	go func() {
		errCh <- a.PlayStream(context.Background(), pcm, "audio/x-pcm;rate=16000;channels=1")
	}()

	// Wait until playback process has actually started
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for playback to start")
	}

	// Close Audio while playback is running
	if err := a.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	// PlayStream must return either context.Canceled or hal.ErrUnavailable
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, hal.ErrUnavailable) && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected PlayStream error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PlayStream did not terminate after Audio.Close()")
	}

	// Re-closing is idempotent
	if err := a.Close(); err != nil {
		t.Fatalf("idempotent Close error: %v", err)
	}
}

func TestAudioLifecycle_ConcurrentCaptureRegistrationAndClose(t *testing.T) {
	// Verify that registering capture sessions concurrently with Close does not race or leak
	a := New(Config{CaptureDevice: "hw:0,1", CaptureRate: 16000, CaptureChannels: 1}, log.New(io.Discard, "", 0))

	var wg sync.WaitGroup
	var activeClosers sync.Map

	// Spawn multiple workers registering sessions directly into internal capture tracking
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			fc := &fakeCloser{Reader: strings.NewReader("sample")}
			_, cancel := context.WithCancel(context.Background())
			sess := &captureSession{cancel: cancel}

			wrapped := &trackedCloser{
				ReadCloser: fc,
				onClose: func() error {
					a.mu.Lock()
					delete(a.captures, sess)
					a.mu.Unlock()
					cancel()
					return fc.Close()
				},
			}
			sess.closer = wrapped

			a.mu.Lock()
			if a.state != audioStateOpen {
				a.mu.Unlock()
				_ = wrapped.Close()
				return
			}
			a.captures[sess] = struct{}{}
			a.mu.Unlock()

			activeClosers.Store(id, fc)
		}(i)
	}

	// Concurrently call Close
	go func() {
		time.Sleep(1 * time.Millisecond)
		_ = a.Close()
	}()

	wg.Wait()
	_ = a.Close()

	// Verify all registered closers were closed
	activeClosers.Range(func(key, value any) bool {
		fc := value.(*fakeCloser)
		if !fc.closed {
			t.Fatalf("closer %v was not closed by Audio.Close()", key)
		}
		return true
	})
}

func TestSetVolumePersistsToConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "vendor-mixer")
	if err := os.WriteFile(script, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, mixer := range []string{script, "amixer"} {
		t.Run(filepath.Base(mixer), func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "last_vendor_volume")
			a := New(Config{
				VolumeScript:    script,
				VolumeStatePath: state,
				MixerRunner: func(_ context.Context, name string, args ...string) ([]byte, error) {
					if name == script && mixer == "amixer" {
						return nil, errors.New("vendor mixer failed")
					}
					if name != mixer {
						t.Errorf("mixer = %q, want %q", name, mixer)
					}
					return nil, nil
				},
			}, log.New(io.Discard, "", 0))
			t.Cleanup(func() { _ = a.Close() })
			if err := a.SetVolume(73); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(state)
			if err != nil || string(got) != "73" {
				t.Fatalf("saved volume = %q, %v", got, err)
			}
		})
	}
}

func TestAudioLifecycle_ConcurrentSetVolumeAndClose(t *testing.T) {
	runnerStarted := make(chan struct{})
	var runnerCalls atomic.Int32

	cfg := Config{
		PlaybackDevice: "default",
		MixerRunner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			runnerCalls.Add(1)
			select {
			case runnerStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	errCh := make(chan error, 1)
	go func() {
		errCh <- a.SetVolume(70)
	}()

	select {
	case <-runnerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SetVolume mixer command to start")
	}

	// Close Audio while SetVolume is running
	if err := a.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	// SetVolume must exit promptly with hal.ErrUnavailable or context.Canceled
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, hal.ErrUnavailable) && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected SetVolume error on Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SetVolume did not terminate upon Audio.Close()")
	}

	// Subsequent SetVolume returns hal.ErrUnavailable and does not invoke MixerRunner
	callsBefore := runnerCalls.Load()
	if err := a.SetVolume(30); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("expected hal.ErrUnavailable, got %v", err)
	}
	if runnerCalls.Load() != callsBefore {
		t.Fatalf("MixerRunner was called after Close: before=%d, after=%d", callsBefore, runnerCalls.Load())
	}
}

func TestAudioLifecycle_ConcurrentSetMutedAndClose(t *testing.T) {
	runnerStarted := make(chan struct{})
	var runnerCalls atomic.Int32

	cfg := Config{
		PlaybackDevice: "default",
		MuteControl:    "Master Playback Switch",
		MixerRunner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			runnerCalls.Add(1)
			select {
			case runnerStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	errCh := make(chan error, 1)
	go func() {
		errCh <- a.SetMuted(true)
	}()

	select {
	case <-runnerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SetMuted mixer command to start")
	}

	if err := a.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, hal.ErrUnavailable) && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected SetMuted error on Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SetMuted did not terminate upon Audio.Close()")
	}

	callsBefore := runnerCalls.Load()
	if err := a.SetMuted(false); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("expected hal.ErrUnavailable, got %v", err)
	}
	if runnerCalls.Load() != callsBefore {
		t.Fatalf("MixerRunner was called after Close: before=%d, after=%d", callsBefore, runnerCalls.Load())
	}
}

func TestAudioLifecycle_HangingMixerTerminatedOnClose(t *testing.T) {
	hangStarted := make(chan struct{})
	cfg := Config{
		PlaybackDevice: "default",
		MixerRunner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			close(hangStarted)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	done := make(chan struct{})
	go func() {
		_, _ = a.Volume()
		close(done)
	}()

	<-hangStarted
	_ = a.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Volume did not unblock after Audio.Close()")
	}
}

func TestAudioLifecycle_MixerErrors(t *testing.T) {
	sentinel := errors.New("amixer broken")
	cfg := Config{
		PlaybackDevice: "default",
		MuteControl:    "Master Switch",
		MixerRunner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return nil, sentinel
		},
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	if _, err := a.Volume(); err == nil {
		t.Fatal("expected volume error on mixer failure")
	}
	if err := a.SetVolume(40); !errors.Is(err, sentinel) {
		t.Fatalf("expected %v, got %v", sentinel, err)
	}
	if err := a.SetMuted(true); !errors.Is(err, sentinel) {
		t.Fatalf("expected %v, got %v", sentinel, err)
	}
	if _, err := a.IsMuted(); !errors.Is(err, sentinel) {
		t.Fatalf("expected %v, got %v", sentinel, err)
	}
}

func TestAudioLifecycle_CloseTimeoutReturnsError(t *testing.T) {
	hangStarted := make(chan struct{})
	unblock := make(chan struct{})
	defer close(unblock)

	cfg := Config{
		PlaybackDevice: "default",
		CloseTimeout:   50 * time.Millisecond,
		MixerRunner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			close(hangStarted)
			// Ignore ctx cancellation to simulate a wedged external command
			<-unblock
			return nil, nil
		},
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	go func() {
		_, _ = a.Volume()
	}()

	<-hangStarted

	err := a.Close()
	if err == nil {
		t.Fatal("expected Close to return error on timeout, got nil")
	}
	if !strings.Contains(err.Error(), "timeout waiting for resources") {
		t.Fatalf("unexpected Close error: %v", err)
	}
}

type hangingProcess struct {
	started chan struct{}
	release chan struct{}
}

func (h *hangingProcess) Start() error {
	close(h.started)
	return nil
}

func (h *hangingProcess) Wait() error {
	<-h.release
	return nil
}

type hangingProcessFactory struct {
	started chan struct{}
	release chan struct{}
}

func (f *hangingProcessFactory) New(_ context.Context, _ process.Spec) process.Process {
	return &hangingProcess{started: f.started, release: f.release}
}

func TestAudioLifecycle_CloseUnifiedTimeoutWithHangingProcess(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	factory := &hangingProcessFactory{started: started, release: release}
	cfg := Config{
		PlaybackDevice: "default",
		ProcessFactory: factory,
		CloseTimeout:   50 * time.Millisecond,
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	go func() {
		_ = a.PlayStream(context.Background(), []byte{0, 1, 2, 3}, "audio/x-pcm;rate=16000;channels=1")
	}()

	<-started

	start := time.Now()
	err := a.Close()
	dur := time.Since(start)

	if err == nil {
		t.Fatal("expected Close error on hanging process, got nil")
	}
	if !strings.Contains(err.Error(), "timeout waiting for resources") {
		t.Fatalf("unexpected Close error: %v", err)
	}
	if dur > 500*time.Millisecond {
		t.Fatalf("Close took too long: %v (expected ~50ms)", dur)
	}

	// Repeated Close after timeout must return the failure, NOT nil
	err2 := a.Close()
	if err2 == nil {
		t.Fatal("expected second Close after timeout to return error, got nil")
	}
	if !strings.Contains(err2.Error(), "timeout waiting for") {
		t.Fatalf("unexpected second Close error: %v", err2)
	}
}

func TestAudioLifecycle_ConcurrentClose(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})

	factory := &hangingProcessFactory{started: started, release: release}
	cfg := Config{
		PlaybackDevice: "default",
		ProcessFactory: factory,
		CloseTimeout:   500 * time.Millisecond,
	}
	a := New(cfg, log.New(io.Discard, "", 0))

	go func() {
		_ = a.PlayStream(context.Background(), []byte{0, 1, 2, 3}, "audio/x-pcm;rate=16000;channels=1")
	}()

	<-started

	// Release process after 50ms so Close finishes cleanly
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(release)
	}()

	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = a.Close()
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d Close error: %v", i, err)
		}
	}
}

func TestAudioMute_StandardVsInvertedControl(t *testing.T) {
	for _, tc := range []struct {
		name         string
		control      string
		inverted     bool
		amixerOut    string
		wantMuted    bool
		wantSetTrue  string
		wantSetFalse string
	}{
		{
			name:         "standard_off_means_muted",
			control:      "Master Playback Switch",
			inverted:     false,
			amixerOut:    "Simple mixer control 'Master Playback Switch',0\n  Playback [off]",
			wantMuted:    true,
			wantSetTrue:  "mute",
			wantSetFalse: "unmute",
		},
		{
			name:         "standard_on_means_unmuted",
			control:      "Master Playback Switch",
			inverted:     false,
			amixerOut:    "Simple mixer control 'Master Playback Switch',0\n  Playback [on]",
			wantMuted:    false,
			wantSetTrue:  "mute",
			wantSetFalse: "unmute",
		},
		{
			name:         "lite_spk_mute_off_means_unmuted",
			control:      "SPK mute",
			inverted:     true,
			amixerOut:    "Simple mixer control 'SPK mute',0\n  Mono: Playback [off]",
			wantMuted:    false,
			wantSetTrue:  "on",
			wantSetFalse: "off",
		},
		{
			name:         "lite_spk_mute_on_means_muted",
			control:      "SPK mute",
			inverted:     true,
			amixerOut:    "Simple mixer control 'SPK mute',0\n  Mono: Playback [on]",
			wantMuted:    true,
			wantSetTrue:  "on",
			wantSetFalse: "off",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs [][]string
			stateStr := tc.amixerOut
			a := New(Config{
				PlaybackDevice: "default",
				MuteControl:    tc.control,
				MuteInverted:   tc.inverted,
				MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
					gotArgs = append(gotArgs, append([]string(nil), args...))
					if len(args) >= 3 && args[0] == "sset" {
						switch args[2] {
						case "mute", "on":
							if args[2] == "on" {
								stateStr = "Simple mixer control '" + tc.control + "',0\n  Playback [on]"
							} else {
								stateStr = "Simple mixer control '" + tc.control + "',0\n  Playback [off]"
							}
						case "unmute", "off":
							if args[2] == "off" {
								stateStr = "Simple mixer control '" + tc.control + "',0\n  Playback [off]"
							} else {
								stateStr = "Simple mixer control '" + tc.control + "',0\n  Playback [on]"
							}
						}
					}
					return []byte(stateStr), nil
				},
			}, discardLogger())
			defer a.Close()

			muted, err := a.IsMuted()
			if err != nil || muted != tc.wantMuted {
				t.Fatalf("IsMuted() = (%v, %v), want (%v, nil)", muted, err, tc.wantMuted)
			}
			if err := a.SetMuted(true); err != nil {
				t.Fatalf("SetMuted(true): %v", err)
			}
			if err := a.SetMuted(false); err != nil {
				t.Fatalf("SetMuted(false): %v", err)
			}
			// Sequence: IsMuted[get], SetMuted(true)[sset, get], SetMuted(false)[sset, get]
			if len(gotArgs) != 5 || gotArgs[1][2] != tc.wantSetTrue || gotArgs[3][2] != tc.wantSetFalse {
				t.Fatalf("unexpected mixer commands: %v", gotArgs)
			}
		})
	}
}

func TestPlayReader_StreamingAndMutePreservation(t *testing.T) {
	r := &playbackRecorder{}
	var mixerCommands []string
	var mutedState atomic.Bool
	mixerRunner := func(_ context.Context, name string, args ...string) ([]byte, error) {
		mixerCommands = append(mixerCommands, strings.Join(args, " "))
		if len(args) >= 3 && args[0] == "sset" && args[1] == "SPK mute" {
			mutedState.Store(args[2] == "on")
		}
		if mutedState.Load() {
			return []byte("Simple mixer control 'SPK mute',0\n  Mono: Playback [on]"), nil
		}
		return []byte("Simple mixer control 'SPK mute',0\n  Mono: Playback [off]"), nil
	}

	a := New(Config{
		ProcessFactory: r,
		MuteControl:    "SPK mute",
		MuteInverted:   true,
		MixerRunner:    mixerRunner,
		DefaultRate:    48000,
		DefaultCh:      2,
	}, log.New(io.Discard, "", 0))
	defer a.Close()

	// 1. PlayReader streaming test
	streamData := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	reader := bytes.NewReader(streamData)
	err := a.PlayReader(context.Background(), reader, "audio/x-pcm;rate=48000;channels=2")
	if err != nil {
		t.Fatalf("PlayReader error: %v", err)
	}
	if !bytes.Equal(r.data, streamData) {
		t.Fatalf("expected streamed data %v, got %v", streamData, r.data)
	}
	// Before mute, inverted SPK mute was explicitly set off
	foundUnmute := false
	for _, cmd := range mixerCommands {
		if strings.Contains(cmd, "SPK mute off") {
			foundUnmute = true
			break
		}
	}
	if !foundUnmute {
		t.Fatalf("expected SPK mute off before playback when unmuted, got %v", mixerCommands)
	}

	// 2. User mute preservation test: when SetMuted(true) was requested, PlayReader must NOT clear SPK mute
	mixerCommands = nil
	if err := a.SetMuted(true); err != nil {
		t.Fatalf("SetMuted error: %v", err)
	}

	r.data = nil
	reader2 := bytes.NewReader(streamData)
	err = a.PlayReader(context.Background(), reader2, "audio/x-pcm;rate=48000;channels=2")
	if err != nil {
		t.Fatalf("PlayReader error while muted: %v", err)
	}
	for _, cmd := range mixerCommands {
		if strings.Contains(cmd, "SPK mute off") {
			t.Fatalf("unexpected SPK mute off executed while user muted: %s", cmd)
		}
	}
}

func TestPlayReader_DuplicateFragmentedMono(t *testing.T) {
	recorder := &playbackRecorder{}
	a := New(Config{ProcessFactory: recorder, DuplicateMono: true}, discardLogger())
	defer a.Close()
	input := []byte{1, 2, 3, 4, 5, 6}
	format := "audio/x-pcm;rate=16000;channels=1"
	if err := a.PlayReader(context.Background(), iotest.OneByteReader(bytes.NewReader(input)), format); err != nil {
		t.Fatal(err)
	}
	want := []byte{1, 2, 1, 2, 3, 4, 3, 4, 5, 6, 5, 6}
	if !bytes.Equal(recorder.data, want) || !strings.Contains(strings.Join(recorder.spec.Args, " "), "-r 16000 -c 2") {
		t.Fatalf("stereo bytes=%v args=%v", recorder.data, recorder.spec.Args)
	}

	r := &monoStereoReader{src: bytes.NewReader([]byte{1, 2, 3})}
	data, err := io.ReadAll(r)
	if !errors.Is(err, io.ErrUnexpectedEOF) || !bytes.Equal(data, want[:4]) {
		t.Fatalf("partial sample: data=%v err=%v", data, err)
	}
}

func TestPlayReader_MuteCannotBeOverwrittenByConcurrentPreplayUnmute(t *testing.T) {
	unmuting := make(chan struct{})
	release := make(chan struct{})
	commands := make(chan string, 2)
	var mutedState atomic.Bool
	a := New(Config{
		ProcessFactory: &playbackRecorder{},
		MuteControl:    "SPK mute",
		MuteInverted:   true,
		MixerRunner: func(ctx context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 3 && args[0] == "sset" {
				action := args[len(args)-1]
				if action == "off" {
					close(unmuting)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				mutedState.Store(action == "on")
				commands <- action
				return nil, nil
			}
			if mutedState.Load() {
				return []byte("Simple mixer control 'SPK mute',0\n  Mono: Playback [on]"), nil
			}
			return []byte("Simple mixer control 'SPK mute',0\n  Mono: Playback [off]"), nil
		},
	}, discardLogger())
	defer a.Close()
	play := make(chan error, 1)
	go func() {
		play <- a.PlayReader(context.Background(), bytes.NewReader([]byte{1, 2, 3, 4}), "audio/x-pcm;rate=16000;channels=2")
	}()
	<-unmuting
	if a.muteMu.TryLock() {
		a.muteMu.Unlock()
		close(release)
		t.Fatal("preplay unmute ran outside the mute command lock")
	}
	muted := make(chan error, 1)
	go func() { muted <- a.SetMuted(true) }()
	close(release)
	if err := <-play; err != nil {
		t.Fatal(err)
	}
	if err := <-muted; err != nil {
		t.Fatal(err)
	}
	if first, last := <-commands, <-commands; first != "off" || last != "on" {
		t.Fatalf("mixer commands ordered %s then %s", first, last)
	}
}

func TestSetMuted_ReadbackVerificationAndEdgeCases(t *testing.T) {
	// 1. Write succeeds (exit 0) but readback stays [off] (reproduces Station Lite SPK mute bug).
	aStuck := New(Config{
		PlaybackDevice: "default",
		MuteControl:    "SPK mute",
		MuteInverted:   true,
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 3 && args[0] == "sset" {
				return nil, nil
			}
			return []byte("Simple mixer control 'SPK mute',0\n  Mono: Playback [off]"), nil
		},
	}, discardLogger())
	defer aStuck.Close()

	if err := aStuck.SetMuted(true); !errors.Is(err, hal.ErrMuteUnverified) {
		t.Fatalf("expected hal.ErrMuteUnverified when readback remained [off], got %v", err)
	}
	st := aStuck.AudioState()
	if st.Muted || !st.MuteKnown || st.MuteRequested == nil || !*st.MuteRequested || st.MuteError == "" {
		t.Fatalf("unexpected AudioState after mismatch: %+v", st)
	}

	// 2. Readback error immediately after successful sset must fail SetMuted.
	readErr := errors.New("i2c timeout on get")
	aReadFail := New(Config{
		PlaybackDevice: "default",
		MuteControl:    "SPK mute",
		MuteInverted:   true,
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "sset" {
				return nil, nil
			}
			return nil, readErr
		},
	}, discardLogger())
	defer aReadFail.Close()

	if err := aReadFail.SetMuted(true); !errors.Is(err, hal.ErrMuteUnverified) || !errors.Is(err, readErr) {
		t.Fatalf("expected wrapped readback error, got %v", err)
	}

	// 3. Missing [on]/[off] tokens or mixed channel tokens must return unknown/partial error (never false unmuted).
	for _, outStr := range []string{
		"Simple mixer control 'Master',0\n  Mono: no state token here",
		"Simple mixer control 'Master',0\n  Front Left: [on]\n  Front Right: [off]",
	} {
		aBadOut := New(Config{
			PlaybackDevice: "default",
			MuteControl:    "Master Switch",
			MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if len(args) >= 2 && args[0] == "get" {
					return []byte(outStr), nil
				}
				return nil, nil
			},
		}, discardLogger())
		if _, err := aBadOut.IsMuted(); !errors.Is(err, hal.ErrMuteUnverified) {
			t.Fatalf("expected ErrMuteUnverified for %q, got %v", outStr, err)
		}
		if err := aBadOut.SetMuted(true); !errors.Is(err, hal.ErrMuteUnverified) {
			t.Fatalf("expected SetMuted ErrMuteUnverified for %q, got %v", outStr, err)
		}
		_ = aBadOut.Close()
	}

	// 4. Multi-amp partial state: 2 amps muted, 1 amp unmuted -> hal.ErrMutePartial.
	ampStates := map[string]bool{
		"fr1": true,
		"fr2": false,
		"wf":  true,
	}
	aMulti := New(Config{
		PlaybackDevice: "default",
		MuteControls:   []string{"fr1", "fr2", "wf"},
		MuteInverted:   true,
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "get" {
				if ampStates[args[1]] {
					return []byte("Mono: [on]"), nil
				}
				return []byte("Mono: [off]"), nil
			}
			if len(args) >= 3 && args[0] == "sset" && args[1] != "fr2" {
				ampStates[args[1]] = args[2] == "on"
			}
			return nil, nil
		},
	}, discardLogger())
	defer aMulti.Close()

	if _, err := aMulti.IsMuted(); !errors.Is(err, hal.ErrMutePartial) {
		t.Fatalf("expected hal.ErrMutePartial for partial multi-amp state, got %v", err)
	}
	if err := aMulti.SetMuted(true); !errors.Is(err, hal.ErrMutePartial) {
		t.Fatalf("expected SetMuted hal.ErrMutePartial when fr2 stayed unmuted, got %v", err)
	}
}

func TestSoftwareVolumeMuteFallback_LifecycleAndRestart(t *testing.T) {
	muteStatePath := t.TempDir() + "/mute_state.json"
	hwVol := 35
	ignoreWrite := false
	newTestFallbackAudio := func(maxLimit int) *Audio {
		return New(Config{
			PlaybackDevice:     "default",
			VolumeMuteFallback: true,
			MuteStatePath:      muteStatePath,
			MaxVolumeLimit:     maxLimit,
			MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if len(args) >= 3 && args[0] == "set" && args[1] == "Master" {
					if !ignoreWrite {
						var v int
						if _, err := fmt.Sscanf(args[2], "%d%%", &v); err == nil {
							hwVol = v
						}
					}
					return nil, nil
				}
				return []byte(fmt.Sprintf("Simple mixer control 'Master',0\n  Front Left: Playback [%d%%]", hwVol)), nil
			},
		}, discardLogger())
	}

	a := newTestFallbackAudio(0)
	if !a.MuteAvailable() || a.HardwareMuteAvailable() {
		t.Fatalf("expected MuteAvailable=true, HardwareMuteAvailable=false; got (%v, %v)", a.MuteAvailable(), a.HardwareMuteAvailable())
	}

	// Mute twice -> hwVol goes to 0, logical Volume() remains 35, repeated mute stays idempotent.
	if err := a.SetMuted(true); err != nil {
		t.Fatalf("SetMuted(true): %v", err)
	}
	if hwVol != 0 {
		t.Fatalf("expected hardware volume 0%%, got %d%%", hwVol)
	}
	if err := a.SetMuted(true); err != nil {
		t.Fatalf("repeated SetMuted(true): %v", err)
	}
	if v, err := a.Volume(); err != nil || v != 35 {
		t.Fatalf("Volume during mute = (%d, %v), want (35, nil)", v, err)
	}
	if m, err := a.IsMuted(); err != nil || !m {
		t.Fatalf("IsMuted during mute = (%v, %v), want (true, nil)", m, err)
	}

	// Volume change while muted updates saved target without unmuting Master.
	if err := a.SetVolume(25); err != nil {
		t.Fatalf("SetVolume(25) while muted: %v", err)
	}
	if hwVol != 0 {
		t.Fatalf("SetVolume while muted leaked audio to hardware (%d%%)", hwVol)
	}
	if v, err := a.Volume(); err != nil || v != 25 {
		t.Fatalf("Volume after SetVolume while muted = (%d, %v), want (25, nil)", v, err)
	}
	_ = a.Close()

	// App restart preserves mute state & saved target 25, then SetMuted(false) restores 25 (NOT 50).
	aRestart := newTestFallbackAudio(0)
	defer aRestart.Close()
	if m, err := aRestart.IsMuted(); err != nil || !m {
		t.Fatalf("expected mute preserved across restart, got (%v, %v)", m, err)
	}
	if err := aRestart.SetMuted(false); err != nil {
		t.Fatalf("SetMuted(false) after restart: %v", err)
	}
	if hwVol != 25 {
		t.Fatalf("expected hardware restored to 25%%, got %d%%", hwVol)
	}
	// Repeated SetMuted(false) is safe and never alters volume.
	if err := aRestart.SetMuted(false); err != nil || hwVol != 25 {
		t.Fatalf("repeated SetMuted(false): hwVol=%d err=%v", hwVol, err)
	}

	// Unknown saved volume before mute must NEVER restore arbitrary 50%.
	unknownPath := t.TempDir() + "/unknown_mute.json"
	if err := os.WriteFile(unknownPath, []byte(`{"muted":true,"saved_volume":0,"known":false}`), 0644); err != nil {
		t.Fatal(err)
	}
	hwVol = 0
	aUnknown := New(Config{
		PlaybackDevice:     "default",
		VolumeMuteFallback: true,
		MuteStatePath:      unknownPath,
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 3 && args[0] == "set" && args[1] == "Master" {
				var v int
				_, _ = fmt.Sscanf(args[2], "%d%%", &v)
				hwVol = v
				return nil, nil
			}
			return []byte(fmt.Sprintf("Simple mixer control 'Master',0\n  Front Left: Playback [%d%%]", hwVol)), nil
		},
	}, discardLogger())
	defer aUnknown.Close()
	if err := aUnknown.SetMuted(false); !errors.Is(err, hal.ErrMuteUnverified) || hwVol != 0 {
		t.Fatalf("unmute with unknown prior volume must fail with hwVol=0, got hwVol=%d err=%v", hwVol, err)
	}

	// Ignored Master write during mute fails verification.
	hwVol = 40
	ignoreWrite = true
	aFail := newTestFallbackAudio(0)
	defer aFail.Close()
	if err := aFail.SetMuted(true); !errors.Is(err, hal.ErrMuteUnverified) {
		t.Fatalf("expected ErrMuteUnverified when Master stayed 40%%, got %v", err)
	}
	ignoreWrite = false

	// SoftwareMixer-only audio (cannot silence Spotify/BT) must NOT masquerade as speaker mute.
	aPCMOnly := New(Config{
		SoftwareMixer:      true,
		VolumeMuteFallback: true,
	}, discardLogger())
	defer aPCMOnly.Close()
	if aPCMOnly.MuteAvailable() {
		t.Fatal("PCM-only SoftwareMixer must not claim MuteAvailable via VolumeMuteFallback")
	}
	if err := aPCMOnly.SetMuted(true); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported for PCM-only SoftwareMixer mute, got %v", err)
	}

	// SharedOutputMixer is advertised ONLY when configured AND !shouldSoftwareScale().
	aShared := New(Config{PlaybackDevice: "default", SharedOutputMixer: true}, discardLogger())
	defer aShared.Close()
	if fmts := aShared.AudioFormats(); !fmts.MixerTopologyKnown || !fmts.SharedOutputMixer {
		t.Fatalf("expected verified SharedOutputMixer in AudioFormats, got %+v", fmts)
	}
	if stShared := aShared.AudioState(); !stShared.MixerTopologyKnown || !stShared.SharedOutputMixer {
		t.Fatalf("expected verified SharedOutputMixer in AudioState, got %+v", stShared)
	}
	aSoftShared := New(Config{PlaybackDevice: "default", SoftwareMixer: true, SharedOutputMixer: true}, discardLogger())
	defer aSoftShared.Close()
	if fmts := aSoftShared.AudioFormats(); fmts.MixerTopologyKnown || fmts.SharedOutputMixer {
		t.Fatalf("SoftwareMixer must never claim verified SharedOutputMixer topology, got %+v", fmts)
	}
}
