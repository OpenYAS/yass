package lite

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"reflect"
	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/drivers/internal/evdev"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func pdmTestFrames(n int) []byte {
	b := make([]byte, n*48)
	for i := 0; i < len(b); i += 2 {
		binary.LittleEndian.PutUint16(b[i:], 1000)
	}
	return b
}

type byteSource struct{ data []byte }

func (s *byteSource) Read(p []byte) (int, error) {
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.data)
	s.data = s.data[n:]
	return n, nil
}

func TestPDMReader_SmallAndOddBuffers(t *testing.T) {
	input := pdmTestFrames(3)
	_, cancel := context.WithCancel(context.Background())
	defer cancel()

	reader := newPDMReader(io.NopCloser(&byteSource{data: input}), nil, cancel)
	defer reader.Close()

	var got []byte
	buf := make([]byte, 1)
	for {
		n, err := reader.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected read error: %v", err)
		}
	}

	// 3 frames (48 bytes each) decimate to 3 samples (6 bytes).
	if len(got) != 6 {
		t.Fatalf("expected 6 bytes, got %d bytes: %x", len(got), got)
	}
}

func TestPDMReader_CloseIdempotent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader := newPDMReader(io.NopCloser(&byteSource{data: pdmTestFrames(1)}), nil, cancel)

	for i := 0; i < 5; i++ {
		if err := reader.Close(); err != nil {
			t.Fatalf("Close error: %v", err)
		}
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("expected context to be canceled on Close")
	}
}

func TestNew_ProfileAndWiring(t *testing.T) {
	st, err := New(newTestOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	st.(*station).led.ledUtilPath = t.TempDir() + "/missing-player"
	st.(*station).led.patternDir = t.TempDir()
	defer func() { _ = st.Close() }()

	caps := st.Capabilities().Normalize()
	if caps.Model != "station-lite" {
		t.Fatalf("unexpected model: %s", caps.Model)
	}
	if !caps.Has(capability.FeatureInputMicSw) || !caps.Has(capability.FeatureLEDPatterns) {
		t.Fatalf("lite must claim mic switch and patterns: %v", caps.Features)
	}
	if st.ID() != "station-lite" || st.Platform() != "yandexmicro" {
		t.Fatalf("identity mismatch: %s / %s", st.ID(), st.Platform())
	}
	if st.Display().IsAvailable() {
		t.Fatal("lite has no display")
	}

	mc, ok := st.Audio().(hal.MultichannelAudioController)
	if !ok {
		t.Fatal("Station Lite Audio must implement MultichannelAudioController")
	}
	info := mc.NativeStreamInfo()
	if info.SampleRate != 48000 || info.Channels != 4 || info.Layout != hal.LayoutMics4Ch {
		t.Fatalf("unexpected lite native stream info: %+v", info)
	}
	if !mc.AECReferenceAvailable() {
		t.Fatal("expected Station Lite to report AECReferenceAvailable true")
	}
	if fc, ok := st.Audio().(hal.AudioFormatsController); !ok {
		t.Fatal("Station Lite Audio must implement AudioFormatsController")
	} else if fmts := fc.AudioFormats(); !fmts.MixerTopologyKnown || !fmts.SharedOutputMixer || fmts.HardwareMuteAvailable {
		t.Fatalf("unexpected Station Lite AudioFormats: %+v", fmts)
	}
	// Init must not modify mixer settings.
	s := st.(*station)
	var commands [][]string
	s.runMixer = func(args ...string) error { commands = append(commands, append([]string(nil), args...)); return nil }
	s.input.mic = evdev.New(s.lg, t.TempDir()+"/missing-mic", s.input.events, s.input.setMuted)
	s.input.touch = evdev.New(s.lg, t.TempDir()+"/missing-touch", s.input.events, nil)
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 0 {
		t.Fatalf("Init must not change mixer controls, got commands: %v", commands)
	}

	// ApplyRecommendedMixer explicitly changes mixer controls.
	if err := s.ApplyRecommendedMixer(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(commands, [][]string{{"sset", "PDM Gain", "36"}, {"sset", "SPK mute", "off"}}) {
		t.Fatalf("mixer commands: %v", commands)
	}
}

func TestStationLite_SpeakerMuteAndMicMuteIndependence(t *testing.T) {
	opts := newTestOptions()
	opts.LiteVolumeStatePath = t.TempDir() + "/last_vendor_volume"
	st, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	s := st.(*station)
	s.input.mic = evdev.New(s.lg, t.TempDir()+"/missing-mic", s.input.events, s.input.setMuted)
	s.input.touch = evdev.New(s.lg, t.TempDir()+"/missing-touch", s.input.events, nil)

	// Verify Station Lite disables broken hardware "SPK mute" and enables software-volume fallback instead.
	var masterVol atomic.Int32
	masterVol.Store(35)
	var cmds [][]string
	mockAudio := alsa.New(alsa.Config{
		PlaybackDevice:     "default",
		VolumeMuteFallback: true,
		MuteStatePath:      opts.LiteVolumeStatePath + ".mute.json",
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			cmds = append(cmds, append([]string(nil), args...))
			if len(args) >= 3 && args[0] == "set" && args[1] == "Master" {
				s := strings.TrimSuffix(args[2], "%")
				v := 0
				for _, r := range s {
					v = v*10 + int(r-'0')
				}
				masterVol.Store(int32(v))
				return nil, nil
			}
			return []byte("Simple mixer control 'Master',0\n  Front Left: Playback 89 [" + string('0'+byte(masterVol.Load()/10)) + string('0'+byte(masterVol.Load()%10)) + "%]"), nil
		},
	}, s.lg)
	defer func() { _ = mockAudio.Close() }()
	s.audio = mockAudio

	if !s.audio.MuteAvailable() || s.audio.HardwareMuteAvailable() {
		t.Fatalf("Lite must expose operational mute via fallback without claiming hardware mute: avail=%v hw=%v",
			s.audio.MuteAvailable(), s.audio.HardwareMuteAvailable())
	}
	if ms := s.audio.MuteStatus(); ms.Mode != hal.MuteModeSoftwareVolume || ms.Hardware {
		t.Fatalf("unexpected Lite initial MuteStatus: %+v", ms)
	}
	if muted, err := st.Audio().IsMuted(); err != nil || muted {
		t.Fatalf("expected speaker unmuted initially, got muted=%v err=%v", muted, err)
	}
	if err := st.Audio().SetMuted(true); err != nil {
		t.Fatalf("SetMuted(true): %v", err)
	}
	if masterVol.Load() != 0 {
		t.Fatalf("expected Master=0%% during software mute, got %d%%", masterVol.Load())
	}
	if v, err := st.Audio().Volume(); err != nil || v != 35 {
		t.Fatalf("expected preserved logical volume 35 during mute, got %d err=%v", v, err)
	}
	if st.Input().IsMicMuted() {
		t.Fatal("speaker SetMuted(true) must not alter microphone mute state")
	}

	s.input.setMuted(true)
	if !st.Input().IsMicMuted() {
		t.Fatal("expected mic muted")
	}
	if err := st.Audio().SetMuted(false); err != nil {
		t.Fatalf("SetMuted(false): %v", err)
	}
	if masterVol.Load() != 35 {
		t.Fatalf("expected Master restored to 35%%, got %d%%", masterVol.Load())
	}
	if muted, err := st.Audio().IsMuted(); err != nil || muted {
		t.Fatalf("expected speaker unmuted after SetMuted(false), got muted=%v err=%v", muted, err)
	}
	if !st.Input().IsMicMuted() {
		t.Fatal("speaker SetMuted(false) must leave microphone mute untouched")
	}
	_ = cmds
}

type closeCounter struct {
	io.Reader
	calls atomic.Int32
	err   error
}

func (s *closeCounter) Close() error { s.calls.Add(1); return s.err }
func TestPDMReaderDelegatesCloseOnceAndPreservesTruncation(t *testing.T) {
	sentinel := errors.New("close failed")
	source := &closeCounter{Reader: bytes.NewReader(pdmTestFrames(1)[:47]), err: sentinel}
	reader := newPDMReader(source, nil, nil)
	if _, err := io.ReadAll(reader); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncation %v", err)
	}
	var wg sync.WaitGroup
	for j := 0; j < 8; j++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := reader.Close(); !errors.Is(err, sentinel) {
				t.Errorf("Close %v", err)
			}
		}()
	}
	wg.Wait()
	if source.calls.Load() != 1 {
		t.Fatalf("source closed %d times", source.calls.Load())
	}
}

func BenchmarkPDMReaderRead(b *testing.B) {
	frames := pdmTestFrames(1000)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reader := newPDMReader(io.NopCloser(&byteSource{data: append([]byte(nil), frames...)}), nil, nil)
		buf := make([]byte, 4096)
		for {
			_, err := reader.Read(buf)
			if err != nil {
				break
			}
		}
	}
}
