package alsa

// Тесты аппаратного управления усилением микрофонов (MicrophoneGainController,
// задача №8). Все операции — через MixerRunner-заглушку; физического железа нет.

import (
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

func newGainAudio(mixerErr error) (*Audio, *[]string) {
	var cmds []string
	var mu sync.Mutex
	runner := func(_ context.Context, name string, args ...string) ([]byte, error) {
		mu.Lock()
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		mu.Unlock()
		if mixerErr != nil {
			return nil, mixerErr
		}
		return []byte("ok"), nil
	}
	a := New(Config{
		MicGainControl: "PDM Gain",
		MicGainMin:     0,
		MicGainMax:     48,
		MixerRunner:    runner,
	}, log.New(io.Discard, "", 0))
	return a, &cmds
}

// (1) Установка допустимого gain: mixer вызывает sset с контролом и значением,
// значение запоминается и читается.
func TestMicGain_SetValidAndReadBack(t *testing.T) {
	a, cmds := newGainAudio(nil)

	if err := a.SetMicrophoneGain(context.Background(), 24); err != nil {
		t.Fatalf("SetMicrophoneGain: %v", err)
	}
	lo, hi := a.MicrophoneGainRange()
	if lo != 0 || hi != 48 {
		t.Fatalf("range = [%d..%d], want [0..48]", lo, hi)
	}
	got, err := a.GetMicrophoneGain(context.Background())
	if err != nil {
		t.Fatalf("GetMicrophoneGain: %v", err)
	}
	if got != 24 {
		t.Fatalf("gain = %d, want 24", got)
	}
	muSafe := func() string {
		a.micGainMu.Lock()
		defer a.micGainMu.Unlock()
		return strings.Join(*cmds, "; ")
	}
	if !strings.Contains(muSafe(), "sset PDM Gain 24") {
		t.Fatalf("expected sset PDM Gain 24, got: %s", muSafe())
	}
}

// (3)+(4) Значения вне допустимого диапазона отвергаются до mixer-вызова.
func TestMicGain_OutOfRangeRejected(t *testing.T) {
	a, cmds := newGainAudio(nil)

	for _, gain := range []int{-1, 49, 1000} {
		if err := a.SetMicrophoneGain(context.Background(), gain); err == nil {
			t.Fatalf("gain %d must be rejected", gain)
		}
	}
	if len(*cmds) != 0 {
		t.Fatalf("out-of-range values must not reach the mixer, got: %v", *cmds)
	}
	if _, err := a.GetMicrophoneGain(context.Background()); err == nil {
		t.Fatal("gain must remain unobserved after rejections")
	}
}

// (5) Ошибка ALSA mixer возвращается вызывающему.
func TestMicGain_MixerError(t *testing.T) {
	mixerErr := errors.New("amixer: cannot find control")
	a, _ := newGainAudio(mixerErr)

	if err := a.SetMicrophoneGain(context.Background(), 24); !errors.Is(err, mixerErr) {
		t.Fatalf("mixer error must be returned, got %v", err)
	}
	if _, err := a.GetMicrophoneGain(context.Background()); err == nil {
		t.Fatal("failed set must not be reported as observed")
	}
}

// (6) Отсутствие микрофонного gain-control: hal.ErrUnsupported.
func TestMicGain_NoControlUnsupported(t *testing.T) {
	a := New(Config{}, log.New(io.Discard, "", 0)) // MicGainControl пуст

	if err := a.SetMicrophoneGain(context.Background(), 24); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
	if _, err := a.GetMicrophoneGain(context.Background()); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}

// (9) Повторный вызов SetMicrophoneGain обновляет наблюдаемое значение.
func TestMicGain_RepeatedSet(t *testing.T) {
	a, _ := newGainAudio(nil)

	if err := a.SetMicrophoneGain(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	if err := a.SetMicrophoneGain(context.Background(), 20); err != nil {
		t.Fatal(err)
	}
	got, err := a.GetMicrophoneGain(context.Background())
	if err != nil || got != 20 {
		t.Fatalf("gain = %d (%v), want 20", got, err)
	}
}

// (10) Concurrent SetMicrophoneGain: команды сериализуются, последнее
// наблюдаемое значение соответствует одному из вызовов, гонок нет.
func TestMicGain_ConcurrentSet(t *testing.T) {
	a, _ := newGainAudio(nil)

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			_ = a.SetMicrophoneGain(context.Background(), v%49)
		}(i)
	}
	wg.Wait()

	if _, err := a.GetMicrophoneGain(context.Background()); err != nil {
		t.Fatalf("gain must be observed after concurrent sets: %v", err)
	}
}

// (11) Отмена контекста: ошибка возвращается promptly, команда не висит.
func TestMicGain_ContextCancelled(t *testing.T) {
	block := make(chan struct{})
	runner := func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		select {
		case <-block:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	a := New(Config{
		MicGainControl: "PDM Gain",
		MicGainMin:     0,
		MicGainMax:     48,
		MixerRunner:    runner,
	}, log.New(io.Discard, "", 0))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.SetMicrophoneGain(ctx, 24) }()

	time.Sleep(30 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		close(block)
		t.Fatal("SetMicrophoneGain did not return after context cancellation")
	}
	close(block)
}

// Ограничение чтения: до первого Set драйвер не выдумывает значение.
func TestMicGain_GetBeforeSetNotInvented(t *testing.T) {
	a, _ := newGainAudio(nil)
	if _, err := a.GetMicrophoneGain(context.Background()); err == nil {
		t.Fatal("driver must not invent a gain value it has not set")
	}
}

func TestMicGain_KernelMixerLiveReadback(t *testing.T) {
	mixer := newFakeKernelMixer()
	mixer.vals["PDM Gain"] = 18

	var amixerCalled bool
	a := New(Config{
		MicGainControl: "PDM Gain",
		MicGainMin:     0,
		MicGainMax:     48,
		KernelMixerFactory: func(string) (KernelMixer, error) {
			return mixer, nil
		},
		MixerRunner: func(context.Context, string, ...string) ([]byte, error) {
			amixerCalled = true
			return []byte("ok"), nil
		},
	}, log.New(io.Discard, "", 0))

	st, err := a.MicrophoneGainState(context.Background())
	if err != nil {
		t.Fatalf("MicrophoneGainState initial: %v", err)
	}
	if st.Gain != 18 || st.Source != hal.MicGainHardware {
		t.Fatalf("got initial state %+v, want Gain=18 Source=%q", st, hal.MicGainHardware)
	}

	// Simulate an external ALSA control update before SetMicrophoneGain.
	mixer.mu.Lock()
	mixer.vals["PDM Gain"] = 31
	mixer.mu.Unlock()

	if got, err := a.GetMicrophoneGain(context.Background()); err != nil || got != 31 {
		t.Fatalf("GetMicrophoneGain = %d (%v), want live kernel value 31", got, err)
	}

	if err := a.SetMicrophoneGain(context.Background(), 27); err != nil {
		t.Fatalf("SetMicrophoneGain(27): %v", err)
	}
	st, err = a.MicrophoneGainState(context.Background())
	if err != nil || st.Gain != 27 || st.Source != hal.MicGainHardware {
		t.Fatalf("after Set(27): %+v err=%v", st, err)
	}
	if amixerCalled {
		t.Fatal("KernelMixer path must handle get/set without invoking amixer")
	}
}

func TestMicGain_AmixerSgetLiveReadback(t *testing.T) {
	sgetOut := []byte("Simple mixer control 'PDM Gain',0\n  Capabilities: volume volume-joined\n  Mono: 24 [50%]\n")
	a := New(Config{
		MicGainControl: "PDM Gain",
		MicGainMin:     0,
		MicGainMax:     48,
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "sget" {
				return sgetOut, nil
			}
			return []byte("ok"), nil
		},
	}, log.New(io.Discard, "", 0))

	st, err := a.MicrophoneGainState(context.Background())
	if err != nil {
		t.Fatalf("MicrophoneGainState from sget: %v", err)
	}
	if st.Gain != 24 || st.Source != hal.MicGainHardware {
		t.Fatalf("got %+v, want Gain=24 Source=%q", st, hal.MicGainHardware)
	}

	// When amixer sget output is unparseable, fallback to cached after Set and unknown before Set.
	sgetOut = []byte("ok")
	if err := a.SetMicrophoneGain(context.Background(), 15); err != nil {
		t.Fatal(err)
	}
	st, err = a.MicrophoneGainState(context.Background())
	if err != nil || st.Gain != 15 || st.Source != hal.MicGainCached {
		t.Fatalf("expected cached fallback 15, got %+v err=%v", st, err)
	}

	aUnset, _ := newGainAudio(nil)
	st, err = aUnset.MicrophoneGainState(context.Background())
	if err == nil || st.Source != hal.MicGainUnknown {
		t.Fatalf("expected unknown error before set with unparseable sget, got %+v err=%v", st, err)
	}
}

func TestMicGain_UnsupportedAndUnavailable(t *testing.T) {
	unsupported := New(Config{}, log.New(io.Discard, "", 0))
	if st, err := unsupported.MicrophoneGainState(context.Background()); !errors.Is(err, hal.ErrUnsupported) || st.Source != hal.MicGainUnknown {
		t.Fatalf("expected ErrUnsupported+unknown, got %+v err=%v", st, err)
	}

	closedAudio, _ := newGainAudio(nil)
	_ = closedAudio.Close()
	if err := closedAudio.SetMicrophoneGain(context.Background(), 10); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("Set after Close: expected ErrUnavailable, got %v", err)
	}
	if _, err := closedAudio.MicrophoneGainState(context.Background()); !errors.Is(err, hal.ErrUnavailable) {
		t.Fatalf("MicrophoneGainState after Close: expected ErrUnavailable, got %v", err)
	}
}
