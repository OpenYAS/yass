package hal

import (
	"sync"
	"testing"
	"time"
)

func TestMockStationHAL(t *testing.T) {
	h := NewMockStationHAL("mock-01", "mock-plat", "Mock Station")
	defer h.Close()

	if h.ID() != "mock-01" {
		t.Errorf("expected ID mock-01, got %s", h.ID())
	}
	if h.Platform() != "mock-plat" {
		t.Errorf("expected Platform mock-plat, got %s", h.Platform())
	}
	if h.Audio() == nil || h.LED() == nil || h.Input() == nil || h.System() == nil || h.Display() == nil {
		t.Fatal("HAL controllers must not be nil")
	}

	// Audio
	if err := h.Audio().SetVolume(45); err != nil {
		t.Fatalf("SetVolume error: %v", err)
	}
	vol, err := h.Audio().Volume()
	if err != nil || vol != 45 {
		t.Errorf("expected volume 45, got %d (err: %v)", vol, err)
	}
	if err := h.Audio().SetVolume(-5); err != nil {
		t.Fatalf("SetVolume error: %v", err)
	}
	if v, _ := h.Audio().Volume(); v != 0 {
		t.Errorf("negative volume must clamp to 0, got %d", v)
	}

	// LED
	if err := h.LED().SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}
	if r, g, b := h.LED().(*MockLedController).GetRGB(); r != 100 || g != 50 || b != 255 {
		t.Errorf("unexpected LED state: %d %d %d", r, g, b)
	}
	if err := h.LED().SetState("listening"); err != nil {
		t.Fatalf("SetState error: %v", err)
	}
	if got := h.LED().(*MockLedController).GetState(); got != "listening" {
		t.Errorf("expected state listening, got %q", got)
	}
	// Addressable LED interface check
	addrLED, ok := h.LED().(AddressableLED)
	if !ok {
		t.Fatal("MockLedController must implement AddressableLED")
	}
	if addrLED.LEDCount() != 3 {
		t.Fatalf("expected 3 LEDs, got %d", addrLED.LEDCount())
	}
	if err := addrLED.SetPixelRGB(1, 10, 20, 30); err != nil {
		t.Fatal(err)
	}

	// Input
	mockInput := h.Input().(*MockInputController)
	mockInput.Emit(InputEvent{Button: ButtonPlayPause, Pressed: true, Time: time.Now()})
	select {
	case ev := <-h.Input().Events():
		if ev.Button != ButtonPlayPause || !ev.Pressed {
			t.Errorf("unexpected input event: %+v", ev)
		}
	case <-time.After(100 * time.Millisecond):
		t.Error("timeout waiting for mock input event")
	}

	// Display
	if err := h.Display().SetText("12:34"); err != nil {
		t.Fatalf("SetText error: %v", err)
	}
	if got := h.Display().(*MockDisplayController).GetText(); got != "12:34" {
		t.Errorf("expected display text 12:34, got %q", got)
	}

	// System stats
	stats, err := h.System().Stats()
	if err != nil {
		t.Fatalf("Stats error: %v", err)
	}
	if stats.CPUArch == "" || stats.NumCPU <= 0 {
		t.Errorf("invalid system stats: %+v", stats)
	}

	// Close
	if err := h.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	if !h.IsClosed() {
		t.Error("expected hal to be closed")
	}

	// Emit after close must not panic and must not deliver new events.
	mockInput.Emit(InputEvent{Button: ButtonAction})
	select {
	case ev, ok := <-h.Input().Events():
		if ok {
			t.Errorf("unexpected live event after close: %+v", ev)
		}
		// ok == false: channel closed by Close, expected.
	default:
	}
}

func TestMockStationHALConcurrentUse(t *testing.T) {
	h := NewMockStationHAL("", "", "")
	defer h.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = h.Audio().SetVolume(i)
			_ = h.LED().SetRGB(uint8(i), 0, 0)
			mock := h.Input().(*MockInputController)
			mock.Emit(InputEvent{Button: ButtonVolumeUp})
			_, _ = h.System().Stats()
		}(i)
	}
	wg.Wait()
}

func BenchmarkMockHAL_SetRGB(b *testing.B) {
	h := NewMockStationHAL("", "", "")
	defer h.Close()
	led := h.LED()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = led.SetRGB(10, 20, 30)
	}
}

func BenchmarkMockHAL_SetVolume(b *testing.B) {
	h := NewMockStationHAL("", "", "")
	defer h.Close()
	audio := h.Audio()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = audio.SetVolume(i % 100)
	}
}

func BenchmarkMockHAL_EmitInputEvent(b *testing.B) {
	h := NewMockStationHAL("", "", "")
	defer h.Close()
	mock := h.Input().(*MockInputController)
	go func() {
		for range h.Input().Events() {
		}
	}()
	ev := InputEvent{Button: ButtonVolumeUp, Pressed: true}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		mock.Emit(ev)
	}
}
