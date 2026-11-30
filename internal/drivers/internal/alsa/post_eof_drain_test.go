package alsa

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/OpenYAS/yass/internal/process"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/hal"
)

// specRecordingFactory captures process.Spec and completes immediately.
type specRecordingFactory struct {
	lastSpec  process.Spec
	stdinData []byte
}

func (f *specRecordingFactory) New(ctx context.Context, spec process.Spec) process.Process {
	f.lastSpec = spec
	if spec.Stdin != nil {
		f.stdinData, _ = io.ReadAll(spec.Stdin)
	}
	return &instantProcess{ctx: ctx}
}

type instantProcess struct {
	ctx context.Context
}

func (*instantProcess) Start() error { return nil }
func (*instantProcess) Wait() error  { return nil }

// hangAfterEOFFactory reads all stdin to EOF, then hangs until ctx is cancelled.
type hangAfterEOFFactory struct{}

func (hangAfterEOFFactory) New(ctx context.Context, spec process.Spec) process.Process {
	return &hangAfterEOFProcess{ctx: ctx, r: spec.Stdin}
}

type hangAfterEOFProcess struct {
	ctx context.Context
	r   io.Reader
}

func (*hangAfterEOFProcess) Start() error { return nil }
func (p *hangAfterEOFProcess) Wait() error {
	if p.r != nil {
		_, _ = io.Copy(io.Discard, p.r) // Drain stdin to EOF
	}
	<-p.ctx.Done() // Hang after EOF until cancelled
	return p.ctx.Err()
}

func TestAudio_PlayStream_WrapRawAsWAV(t *testing.T) {
	rawPCM := make([]byte, 48000*4) // 1s 48kHz stereo

	// Case 1: WrapRawAsWAV = true
	rec1 := &specRecordingFactory{}
	a1 := New(Config{
		ProcessFactory: rec1,
		PlaybackDevice: "default",
		DefaultRate:    48000,
		DefaultCh:      2,
		WrapRawAsWAV:   true,
	}, discardLogger())
	defer a1.Close()

	if err := a1.PlayStream(context.Background(), rawPCM, "audio/x-pcm;rate=48000;channels=2"); err != nil {
		t.Fatalf("PlayStream WrapRawAsWAV=true failed: %v", err)
	}
	if len(rec1.lastSpec.Args) != 3 || rec1.lastSpec.Args[0] != "-D" || rec1.lastSpec.Args[1] != "default" || rec1.lastSpec.Args[2] != "-q" {
		t.Fatalf("unexpected aplay args for WrapRawAsWAV=true: %v", rec1.lastSpec.Args)
	}
	if !audio.IsWAV(rec1.stdinData) {
		t.Fatal("expected stdin to be valid WAV")
	}

	// Case 2: WrapRawAsWAV = false (legacy raw PCM)
	rec2 := &specRecordingFactory{}
	a2 := New(Config{
		ProcessFactory: rec2,
		PlaybackDevice: "default",
		DefaultRate:    48000,
		DefaultCh:      2,
		WrapRawAsWAV:   false,
	}, discardLogger())
	defer a2.Close()

	if err := a2.PlayStream(context.Background(), rawPCM, "audio/x-pcm;rate=48000;channels=2"); err != nil {
		t.Fatalf("PlayStream WrapRawAsWAV=false failed: %v", err)
	}
	hasRaw := false
	for _, arg := range rec2.lastSpec.Args {
		if arg == "raw" {
			hasRaw = true
			break
		}
	}
	if !hasRaw {
		t.Fatalf("expected -t raw in aplay args for WrapRawAsWAV=false: %v", rec2.lastSpec.Args)
	}
	if audio.IsWAV(rec2.stdinData) {
		t.Fatal("expected raw PCM in stdin for WrapRawAsWAV=false, got WAV")
	}
}

func TestAudio_PlayReader_PostEOFDrainTimeout(t *testing.T) {
	// Process hangs after EOF; expiration must reap it and report failed playback.
	f := hangAfterEOFFactory{}
	a := New(Config{
		ProcessFactory:      f,
		PlaybackDevice:      "default",
		DefaultRate:         48000,
		DefaultCh:           2,
		PostEOFDrainTimeout: 50 * time.Millisecond,
	}, discardLogger())
	defer a.Close()

	pcm := make([]byte, 1024)
	r := bytes.NewReader(pcm)

	start := time.Now()
	err := a.PlayReader(context.Background(), r, "audio/x-pcm;rate=48000;channels=2")
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a post-EOF drain timeout, got: %v", err)
	}
	if elapsed < 40*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("unexpected elapsed duration: %v", elapsed)
	}
}

func TestAudio_PlayReader_CancelBeforeEOF_WithDrainTimeout(t *testing.T) {
	// If caller cancels before EOF, PlayReader must return context.Canceled even with PostEOFDrainTimeout set.
	pr, pw := blockedStreamPair()
	defer pw.Close()

	f := blockingPlaybackFactory{}
	a := New(Config{
		ProcessFactory:      f,
		DefaultRate:         48000,
		DefaultCh:           2,
		PostEOFDrainTimeout: 50 * time.Millisecond,
	}, discardLogger())
	defer a.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	playDone := make(chan error, 1)
	go func() {
		playDone <- a.PlayReader(ctx, pr, "audio/x-pcm;rate=48000;channels=2")
	}()

	<-pr.started
	cancel()

	select {
	case err := <-playDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on caller cancel, got: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PlayReader did not return after context cancellation")
	}

	buf := make([]byte, 1)
	if _, err := pr.Read(buf); err == nil {
		t.Fatal("expected owned reader to be closed on cancellation")
	}
}

func TestAudio_PlayReader_CloseDuringDrain(t *testing.T) {
	// If Close() is called while PlayReader is running with PostEOFDrainTimeout, it returns hal.ErrUnavailable.
	f := hangAfterEOFFactory{}
	a := New(Config{
		ProcessFactory:      f,
		PlaybackDevice:      "default",
		DefaultRate:         48000,
		DefaultCh:           2,
		PostEOFDrainTimeout: 500 * time.Millisecond,
	}, discardLogger())

	pcm := make([]byte, 1024)
	r := bytes.NewReader(pcm)

	playDone := make(chan error, 1)
	go func() {
		playDone <- a.PlayReader(context.Background(), r, "audio/x-pcm;rate=48000;channels=2")
	}()

	time.Sleep(20 * time.Millisecond) // Ensure PlayReader reached hang-after-EOF
	if err := a.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	select {
	case err := <-playDone:
		if err != nil && !errors.Is(err, hal.ErrUnavailable) {
			t.Fatalf("unexpected error on Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PlayReader did not unblock on Close")
	}
}
