package alsa

import (
	"context"
	"errors"
	"io"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/internal/process"
	"github.com/OpenYAS/yass/pkg/hal"
)

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

// blockingPlaybackFactory joins its stdin copy just like exec.Cmd.Wait.
type blockingPlaybackFactory struct{}

func (blockingPlaybackFactory) New(ctx context.Context, spec process.Spec) process.Process {
	return &blockingPlaybackProcess{ctx: ctx, reader: spec.Stdin}
}

type blockingPlaybackProcess struct {
	ctx    context.Context
	reader io.Reader
}

func (*blockingPlaybackProcess) Start() error { return nil }
func (p *blockingPlaybackProcess) Wait() error {
	_, _ = io.Copy(io.Discard, p.reader)
	return p.ctx.Err()
}

type observedPipeReader struct {
	*io.PipeReader
	started chan struct{}
	once    sync.Once
}

func (r *observedPipeReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	return r.PipeReader.Read(p)
}

func blockedStreamPair() (*observedPipeReader, *io.PipeWriter) {
	pr, pw := io.Pipe()
	return &observedPipeReader{PipeReader: pr, started: make(chan struct{})}, pw
}

// TestAudio_CloseDuringBlockedStreamingPlayback is the Audio-level regression
// for the YASS v9 hang: Audio.Close() must complete and PlayReader must
// return while the source reader is blocked, and the owned reader must be
// closed by the SDK.
func TestAudio_CloseDuringBlockedStreamingPlayback(t *testing.T) {
	pr, pw := blockedStreamPair()
	defer pw.Close()

	f := blockingPlaybackFactory{}
	a := New(Config{ProcessFactory: f, DefaultRate: 48000, DefaultCh: 2}, discardLogger())

	playDone := make(chan error, 1)
	go func() {
		playDone <- a.PlayReader(context.Background(), pr, "audio/x-pcm;rate=48000;channels=2")
	}()

	<-pr.started

	closeDone := make(chan error, 1)
	go func() { closeDone <- a.Close() }()

	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Audio.Close hung during blocked streaming playback")
	}

	select {
	case err := <-playDone:
		if !errors.Is(err, hal.ErrUnavailable) {
			t.Fatalf("expected hal.ErrUnavailable after Close, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PlayReader did not return after Close")
	}

	// Ownership contract: the SDK closed the owned reader to unblock the copy.
	buf := make([]byte, 1)
	if _, err := pr.Read(buf); err == nil {
		t.Fatal("expected owned reader to be closed by the SDK")
	}
}

// TestAudio_PlayReader_CancelReturnsContextCanceled verifies that cancelling
// the caller's context (without Close) returns context.Canceled, and the
// owned reader is closed exactly once.
func TestAudio_PlayReader_CancelReturnsContextCanceled(t *testing.T) {
	pr, pw := blockedStreamPair()
	defer pw.Close()

	f := blockingPlaybackFactory{}
	a := New(Config{ProcessFactory: f, DefaultRate: 48000, DefaultCh: 2}, discardLogger())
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
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PlayReader did not return after context cancellation")
	}

	buf := make([]byte, 1)
	if _, err := pr.Read(buf); err == nil {
		t.Fatal("expected owned reader to be closed by the SDK on cancellation")
	}
}

// TestAudio_StopPlaybackDuringBlockedStreamingPlayback verifies that
// StopPlayback unblocks a wedged PlayReader without closing the Audio.
func TestAudio_StopPlaybackDuringBlockedStreamingPlayback(t *testing.T) {
	pr, pw := blockedStreamPair()
	defer pw.Close()

	f := blockingPlaybackFactory{}
	a := New(Config{ProcessFactory: f, DefaultRate: 48000, DefaultCh: 2, DuplicateMono: true}, discardLogger())
	defer a.Close()

	playDone := make(chan error, 1)
	go func() {
		playDone <- a.PlayReader(context.Background(), pr, "audio/x-pcm;rate=48000;channels=1")
	}()

	<-pr.started

	stopped := make(chan error, 1)
	go func() { stopped <- a.StopPlayback() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("StopPlayback: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("StopPlayback did not return")
	}

	select {
	case err := <-playDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected PlayReader error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PlayReader did not return after StopPlayback")
	}
}
