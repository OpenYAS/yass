package fbscreen

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

func TestScreen_DiscoveryAndUnavailable(t *testing.T) {
	s := New(nil, Config{SysfsGraphicsRoot: t.TempDir(), DevRoots: []string{t.TempDir()}})
	if s.IsAvailable() {
		t.Fatal("missing framebuffer must report unavailable")
	}
	if err := s.SetText("12:34"); err != hal.ErrUnavailable {
		t.Fatalf("SetText without fb: got %v, want ErrUnavailable", err)
	}
	if err := s.Clear(); err != hal.ErrUnavailable {
		t.Fatalf("Clear without fb: got %v, want ErrUnavailable", err)
	}
}

func TestScreen_OrionRenderAndRefreshLoop(t *testing.T) {
	sysfs := t.TempDir()
	devDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sysfs, "fb0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sysfs, "fb1"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sysfs, "fb0", "name"), []byte("ring\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sysfs, "fb1", "name"), []byte("YNDX LED screen\n"), 0o644)

	fbFile := filepath.Join(devDir, "fb1")
	_ = os.WriteFile(fbFile, make([]byte, 21*12*3), 0o600)

	var mu sync.Mutex
	var writes [][]byte
	unblankCalls := 0
	s := New(nil, Config{
		SysfsGraphicsRoot: sysfs,
		DevRoots:          []string{devDir},
		RefreshInterval:   10 * time.Millisecond,
		Probe: func() (string, Info, bool) {
			return fbFile, Info{Width: 21, Height: 12, BitsPerPixel: 24, LineLength: 21 * 3, RedOffset: 0, GreenOffset: 8, BlueOffset: 16}, true
		},
		UnblankFunc: func(p string) error {
			if p != fbFile {
				t.Fatalf("unblank path=%s, want %s", p, fbFile)
			}
			unblankCalls++
			return nil
		},
		WriteFrame: func(_ string, frame []byte) error {
			mu.Lock()
			writes = append(writes, append([]byte(nil), frame...))
			mu.Unlock()
			return nil
		},
	})

	if !s.IsAvailable() {
		t.Fatal("expected IsAvailable true")
	}
	if err := s.SetText("12:34"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(300 * time.Millisecond)
	for {
		mu.Lock()
		n := len(writes)
		mu.Unlock()
		if n >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	if len(writes) < 3 {
		mu.Unlock()
		t.Fatalf("expected >= 3 periodic refresh writes, got %d", len(writes))
	}
	first := writes[0]
	mu.Unlock()
	if len(first) != 21*12*3 || bytes.Equal(first, make([]byte, len(first))) {
		t.Fatal("rendered frame must be non-empty 21x12 RGB888")
	}
	if unblankCalls != 1 {
		t.Fatalf("expected 1 unblank call, got %d", unblankCalls)
	}

	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	afterClear := len(writes)
	last := writes[afterClear-1]
	mu.Unlock()
	if !bytes.Equal(last, make([]byte, 21*12*3)) {
		t.Fatal("Clear must write blank frame")
	}
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	afterSleep := len(writes)
	mu.Unlock()
	if afterSleep != afterClear {
		t.Fatalf("refresh loop kept firing after Clear: %d -> %d", afterClear, afterSleep)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestScreen_MaxStrideBGRAAndPixelPacking(t *testing.T) {
	info := Info{
		Width: 25, Height: 16, BitsPerPixel: 32, LineLength: 128,
		RedOffset: 16, GreenOffset: 8, BlueOffset: 0, // BGRA/BGRX
	}
	frame := RenderTextFrame(info, "88", [3]uint8{0x10, 0x20, 0x30})
	if len(frame) != 128*16 {
		t.Fatalf("frame len=%d, want %d", len(frame), 128*16)
	}
	// Check at least one lit pixel uses BGR byte order (B=0x30, G=0x20, R=0x10, A=0xff).
	wantPx := []byte{0x30, 0x20, 0x10, 0xff}
	if !bytes.Contains(frame, wantPx) {
		t.Fatalf("expected BGRA pixel %x in frame", wantPx)
	}
}

func TestScreen_ConcurrentSetTextClearClose(t *testing.T) {
	s := New(nil, Config{
		RefreshInterval: 2 * time.Millisecond,
		Probe: func() (string, Info, bool) {
			return "/dev/fb1", Info{Width: 21, Height: 12, BitsPerPixel: 24, LineLength: 21 * 3, RedOffset: 0, GreenOffset: 8, BlueOffset: 16}, true
		},
		UnblankFunc: func(string) error { return nil },
		WriteFrame:  func(string, []byte) error { return nil },
	})
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if i%3 == 0 {
					_ = s.Clear()
				} else {
					_ = s.SetText("12:34")
				}
			}
		}(g)
	}
	time.Sleep(15 * time.Millisecond)
	_ = s.Close()
	wg.Wait()
	if s.IsAvailable() {
		t.Fatal("closed screen must report unavailable")
	}
}
