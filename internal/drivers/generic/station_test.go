package generic

import (
	"errors"
	"io"
	"log"
	"testing"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

func TestSoftwareMixer(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	audio := st.Audio()
	if err := audio.SetVolume(0); err != nil {
		t.Fatal(err)
	}
	vol, err := audio.Volume()
	if err != nil {
		t.Fatal(err)
	}
	if vol != 0 {
		t.Fatalf("expected volume 0, got %d", vol)
	}

	// Mute is unsupported and must not silently succeed.
	if err := audio.SetMuted(true); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from SetMuted, got %v", err)
	}
	if _, err := audio.IsMuted(); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from IsMuted, got %v", err)
	}
}

func TestStopPlaybackBeforeStart(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.Audio().StopPlayback(); err != nil {
		t.Fatalf("StopPlayback before start failed: %v", err)
	}
}

func TestConsoleLED(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*station)

	if err := s.led.SetRGB(10, 20, 30); err != nil {
		t.Fatal(err)
	}
	if c := s.led.GetColor(); c != (led.Color{10, 20, 30}) {
		t.Fatalf("unexpected color: %v", c)
	}
	if err := s.led.SetState("muted"); err != nil {
		t.Fatal(err)
	}
	if c := s.led.GetColor(); c != (led.Color{255, 0, 0}) {
		t.Fatalf("unexpected state color: %v", c)
	}
	if err := s.led.PlayPattern("boot"); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from PlayPattern, got %v", err)
	}
	if s.led.PatternAvailable() {
		t.Fatal("generic PatternAvailable must be false")
	}
}
