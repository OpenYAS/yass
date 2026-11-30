package platform

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

type blockedLED struct {
	mu      sync.Mutex
	colors  [][3]uint8
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockedLED) SetRGB(r, g, blue uint8) error {
	if r == 255 {
		b.once.Do(func() {
			close(b.entered)
			<-b.release
		})
	}
	b.mu.Lock()
	b.colors = append(b.colors, [3]uint8{r, g, blue})
	b.mu.Unlock()
	return nil
}

func (b *blockedLED) SetState(state led.NamedState) error { return led.SetState(b, state) }
func (b *blockedLED) PlayPattern(string) error            { return nil }
func (b *blockedLED) Stop() error                         { return b.SetRGB(0, 0, 0) }
func (b *blockedLED) RGBAvailable() bool                  { return true }
func (b *blockedLED) PatternAvailable() bool              { return true }

func TestLEDController_DirectWriteJoinsAnimation(t *testing.T) {
	sub := &blockedLED{entered: make(chan struct{}), release: make(chan struct{})}
	controller := newLEDController(sub)
	var once sync.Once
	release := func() { once.Do(func() { close(sub.release) }) }
	t.Cleanup(func() { release(); _ = controller.Stop() })
	if err := controller.PlayPatternData(context.Background(), "loop\nFF0000 10000\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sub.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("animation did not start")
	}
	done := make(chan error, 1)
	go func() { done <- controller.SetRGB(0, 255, 0) }()
	select {
	case err := <-done:
		t.Fatalf("direct write returned before old frame completed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("direct write did not finish")
	}
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if len(sub.colors) < 2 || sub.colors[len(sub.colors)-1] != ([3]uint8{0, 255, 0}) {
		t.Fatalf("old frame overwrote direct write: %v", sub.colors)
	}
}

type mockAddressableSubsystem struct {
	blockedLED
	allColors [][][3]uint8
}

func (m *mockAddressableSubsystem) LEDCount() int                              { return 3 }
func (m *mockAddressableSubsystem) SetPixelRGB(index int, r, g, b uint8) error { return nil }
func (m *mockAddressableSubsystem) SetAllRGB(colors [][3]uint8) error {
	m.mu.Lock()
	m.allColors = append(m.allColors, colors)
	m.mu.Unlock()
	return nil
}

func TestLEDController_PreservesMultiLEDColors(t *testing.T) {
	sub := &mockAddressableSubsystem{}
	controller := newLEDController(sub)
	// Play 3-color frame pattern
	err := controller.PlayPatternData(context.Background(), "FF0000 00FF00 0000FF 50\n")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if len(sub.allColors) == 0 {
		t.Fatal("expected SetAllRGB to be called on AddressableLEDSubsystem, but it was not called")
	}
	firstFrame := sub.allColors[0]
	if len(firstFrame) != 3 {
		t.Fatalf("expected 3 colors in frame, got %d", len(firstFrame))
	}
	if firstFrame[0] != ([3]uint8{255, 0, 0}) || firstFrame[1] != ([3]uint8{0, 255, 0}) || firstFrame[2] != ([3]uint8{0, 0, 255}) {
		t.Fatalf("color mismatch: got %v", firstFrame)
	}
}

func TestLEDController_AddressableCapabilityGating(t *testing.T) {
	// Subsystem without AddressableLEDSubsystem
	plainSub := &blockedLED{}
	plainCtrl := newLEDController(plainSub)
	if _, ok := plainCtrl.(hal.AddressableLED); ok {
		t.Fatal("controller for non-addressable driver must NOT implement hal.AddressableLED")
	}

	// Subsystem with AddressableLEDSubsystem
	addrSub := &mockAddressableSubsystem{}
	addrCtrl := newLEDController(addrSub)
	addrLED, ok := addrCtrl.(hal.AddressableLED)
	if !ok {
		t.Fatal("controller for addressable driver MUST implement hal.AddressableLED")
	}
	if addrLED.LEDCount() != 3 {
		t.Fatalf("expected LEDCount 3, got %d", addrLED.LEDCount())
	}
	// Strict length validation
	if err := addrLED.SetAllRGB([][3]uint8{{1, 2, 3}}); err == nil {
		t.Fatal("expected error on too few colors for SetAllRGB")
	}
}
