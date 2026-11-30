package process

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExecProcessLetsChildHandleSIGTERM(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux process signals")
	}
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	cleaned := filepath.Join(dir, "cleaned")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var process OwnedProcess
	done := make(chan error, 1)
	go func() {
		done <- process.Run(ctx, Spec{
			Name:           "sh",
			Args:           []string{"-c", `trap 'touch "$2"; exit 0' TERM; touch "$1"; while :; do sleep 0.02; done`, "child", ready, cleaned},
			TerminateGrace: 250 * time.Millisecond,
		})
	}()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("subprocess exited before it was ready: %v", err)
		case <-deadline.C:
			t.Fatal("subprocess did not register its signal handler")
		case <-ticker.C:
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled subprocess did not exit")
	}
	if _, err := os.Stat(cleaned); err != nil {
		t.Fatalf("did not observe cleanup from the SIGTERM handler: %v", err)
	}
}

// closeSpy counts Close calls on a reader. Used to verify the ownership
// contract: OwnedProcess closes an owned io.ReadCloser at most once, and
// only on cancellation.
type closeSpy struct {
	io.Reader

	mu          sync.Mutex
	closes      int
	closed      chan struct{}
	once        sync.Once
	readStarted chan struct{}
	readOnce    sync.Once
}

func newCloseSpy(r io.Reader) *closeSpy {
	return &closeSpy{Reader: r, closed: make(chan struct{}), readStarted: make(chan struct{})}
}

func (c *closeSpy) Read(p []byte) (int, error) {
	c.readOnce.Do(func() { close(c.readStarted) })
	return c.Reader.Read(p)
}

func (c *closeSpy) Close() error {
	c.mu.Lock()
	c.closes++
	c.mu.Unlock()
	c.once.Do(func() { close(c.closed) })
	if closer, ok := c.Reader.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (c *closeSpy) closeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closes
}

func (c *closeSpy) waitClosed(d time.Duration) bool {
	select {
	case <-c.closed:
		return true
	case <-time.After(d):
		return false
	}
}

// ctxWaitProcess models a child whose Wait blocks until its context is done
// (like a real process killed on cancellation).
type ctxWaitProcess struct {
	ctx context.Context
}

func (p *ctxWaitProcess) Start() error { return nil }
func (p *ctxWaitProcess) Wait() error {
	<-p.ctx.Done()
	return p.ctx.Err()
}

type ctxWaitFactory struct {
	mu      sync.Mutex
	started chan struct{}
	seen    int
}

func (f *ctxWaitFactory) New(ctx context.Context, _ Spec) Process {
	f.mu.Lock()
	f.seen++
	if f.started != nil && f.seen == 1 {
		close(f.started)
	}
	f.mu.Unlock()
	return &ctxWaitProcess{ctx: ctx}
}

// copyingCtxWaitFactory additionally mimics exec's stdin copier: a goroutine
// drains Stdin until it returns an error. With it, a blocked Read on the
// caller's reader exists while the job runs, making the ownership contract
// deterministic under test.
type copyingCtxWaitFactory struct {
	mu      sync.Mutex
	started chan struct{}
	seen    int
}

func (f *copyingCtxWaitFactory) New(ctx context.Context, spec Spec) Process {
	f.mu.Lock()
	f.seen++
	if f.started != nil && f.seen == 1 {
		close(f.started)
	}
	f.mu.Unlock()
	return &copyingCtxWaitProcess{reader: spec.Stdin, ctx: ctx}
}

type copyingCtxWaitProcess struct {
	reader io.Reader
	ctx    context.Context
}

func (p *copyingCtxWaitProcess) Start() error { return nil }
func (p *copyingCtxWaitProcess) Wait() error {
	_, _ = io.Copy(io.Discard, p.reader)
	return p.ctx.Err()
}

// errReader returns a fixed error from every Read; models a source that
// fails mid-stream.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// realStdinChild returns a child command that blocks reading its stdin until
// EOF, available on the current host.
func realStdinChild(t *testing.T) (name string, args []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("more"); err != nil {
			t.Skip("more.exe is not available on this host")
		}
		return "more", nil
	}
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat is not available on this host")
	}
	return "cat", nil
}

// waitGoroutinesStable waits until the goroutine count returns to (baseline +
// tolerance) or the deadline expires; returns the settled count.
func waitGoroutinesStable(baseline, tolerance int, deadline time.Duration) int {
	limit := time.Now().Add(deadline)
	n := runtime.NumGoroutine()
	for time.Now().Before(limit) {
		n = runtime.NumGoroutine()
		if n <= baseline+tolerance {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return n
}

// TestOwnedProcess_Run_CancelUnblocksBlockedStdin_RealExec is the headline
// regression test for the YASS v9 hang: a blocking io.Reader (io.Pipe with no
// writer) must not leave OwnedProcess.Run blocked after the owning context is
// cancelled. Before the fix, exec's stdin copier goroutine stayed blocked in
// PipeReader.Read forever and Run never returned.
func TestOwnedProcess_Run_CancelUnblocksBlockedStdin_RealExec(t *testing.T) {
	name, args := realStdinChild(t)

	baseline := runtime.NumGoroutine()

	// io.Pipe with an open writer and no writes: Read blocks forever.
	pr, pw := io.Pipe()
	defer pw.Close() // test-side handle; the SDK closes pr via the contract

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := &OwnedProcess{}
	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx, Spec{Name: name, Args: args, Stdin: pr})
	}()

	// Give the child and exec's stdin copier time to block in Read.
	time.Sleep(500 * time.Millisecond)

	start := time.Now()
	cancel()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OwnedProcess.Run did not return within 5s after context cancellation: blocked stdin leak")
	}
	t.Logf("Run returned %v after %v", context.Canceled, time.Since(start))

	// Ownership contract: the SDK must have closed the owned io.ReadCloser
	// to unblock the pending Read.
	if !prClosedBySDK(t, pr) {
		t.Fatal("expected OwnedProcess to close the owned io.ReadCloser on cancellation")
	}

	// No goroutine leaks: exec's copier and the cancelation watchdog must
	// both be gone.
	if n := waitGoroutinesStable(baseline, 2, 3*time.Second); n > baseline+2 {
		t.Fatalf("goroutine leak: baseline %d, settled %d", baseline, n)
	}
}

// prClosedBySDK reports whether reading from pr now fails, i.e. the reader
// was closed by the SDK (io.Pipe Read after Close returns io.ErrClosedPipe).
func prClosedBySDK(t *testing.T, pr io.Reader) bool {
	t.Helper()
	type Closer interface{ Close() error }
	// pr itself is the closed end; probe with a fresh Read on the pipe.
	buf := make([]byte, 1)
	_, err := pr.Read(buf)
	return err != nil
}

// TestOwnedProcess_Run_EOFStdin_RealExec verifies a normal EOF completion
// through the real exec path: the source is NOT closed by the SDK.
func TestOwnedProcess_Run_EOFStdin_RealExec(t *testing.T) {
	name, args := realStdinChild(t)

	pr, pw := io.Pipe()
	spy := newCloseSpy(pr)
	// Feed data then EOF from a writer goroutine.
	go func() {
		_, _ = io.WriteString(pw, "hello stream\n")
		_ = pw.Close()
	}()

	p := &OwnedProcess{}
	err := p.Run(context.Background(), Spec{Name: name, Args: args, Stdin: spy})
	if err != nil {
		t.Fatalf("expected clean EOF run, got %v", err)
	}
	if n := spy.closeCount(); n != 0 {
		t.Fatalf("SDK must not close the caller's reader on successful completion, closes=%d", n)
	}
}

// TestOwnedProcess_Run_ReadError_RealExec verifies that a source read error
// surfaces from Run (the child sees stdin EOF because exec closes the pipe).
func TestOwnedProcess_Run_ReadError_RealExec(t *testing.T) {
	name, args := realStdinChild(t)

	sentinel := errors.New("source read failure")
	p := &OwnedProcess{}
	err := p.Run(context.Background(), Spec{Name: name, Args: args, Stdin: errReader{err: sentinel}})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected source error %v, got %v", sentinel, err)
	}
}

// TestOwnedProcess_Run_OwnedReadCloserClosedOnCancel verifies the ownership
// contract through OwnedProcess with a fake (ctx-responsive) child whose
// copier goroutine blocks in Read exactly like exec's stdin copier.
func TestOwnedProcess_Run_OwnedReadCloserClosedOnCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	spy := newCloseSpy(pr)
	f := &copyingCtxWaitFactory{started: make(chan struct{})}
	p := &OwnedProcess{Factory: f}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runDone := make(chan error, 1)
	go func() {
		runDone <- p.Run(ctx, Spec{Name: "fake", Stdin: spy})
	}()
	<-spy.readStarted

	cancel()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	if !spy.waitClosed(2 * time.Second) {
		t.Fatal("owned io.ReadCloser was not closed on cancellation")
	}
	if n := spy.closeCount(); n != 1 {
		t.Fatalf("owned reader must be closed exactly once, closes=%d", n)
	}
}

// TestOwnedProcess_Run_TimeoutBlockedStdin verifies that Spec.Timeout bounds a
// run whose Stdin blocks, returning context.DeadlineExceeded.
func TestOwnedProcess_Run_TimeoutBlockedStdin(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	p := &OwnedProcess{Factory: &ctxWaitFactory{}}
	err := p.Run(context.Background(), Spec{Name: "fake", Stdin: pr, Timeout: 300 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

// TestOwnedProcess_ConcurrentStopAndCancel verifies that Stop and context
// cancellation racing together both terminate promptly and remain idempotent,
// and that a Read actually blocked in the copier gets unblocked (owned reader
// closed exactly once).
func TestOwnedProcess_ConcurrentStopAndCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	spy := newCloseSpy(pr)
	f := &copyingCtxWaitFactory{started: make(chan struct{})}
	p := &OwnedProcess{Factory: f}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := p.Start(ctx, Spec{Name: "fake", Stdin: spy}); err != nil {
		t.Fatal(err)
	}
	<-spy.readStarted

	stopDone := make(chan error, 1)
	go func() { stopDone <- p.Stop() }()
	cancel()

	select {
	case <-stopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not return under concurrent cancellation")
	}
	// Repeat Stop must be a no-op and return immediately.
	done := make(chan error, 1)
	go func() { done <- p.Stop() }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("second Stop did not return immediately")
	}
	if !spy.waitClosed(2 * time.Second) {
		t.Fatal("owned reader was not closed by Stop/cancel")
	}
	if n := spy.closeCount(); n != 1 {
		t.Fatalf("owned reader must be closed exactly once, closes=%d", n)
	}
}

// TestStdinCanceler_ClosesOwnedReaderOnCancel verifies the watchdog directly:
// cancellation closes an owned io.Closer exactly once.
func TestStdinCanceler_ClosesOwnedReaderOnCancel(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	spy := newCloseSpy(pr)
	ctx, cancel := context.WithCancel(context.Background())
	c := newStdinCanceler(ctx, spy)

	readDone := make(chan error, 1)
	go func() { _, err := c.Read(make([]byte, 1)); readDone <- err }()
	<-spy.readStarted
	cancel()
	if !spy.waitClosed(2 * time.Second) {
		t.Fatal("cancelation did not close the owned reader")
	}
	<-c.done
	<-readDone
	if n := spy.closeCount(); n != 1 {
		t.Fatalf("reader must be closed exactly once, closes=%d", n)
	}
}

// TestStdinCanceler_ReadAfterCancelReturnsCtxErr verifies that a Read issued
// after cancellation fails fast without touching the source.
func TestStdinCanceler_ReadAfterCancelReturnsCtxErr(t *testing.T) {
	calls := 0
	src := readerFunc(func([]byte) (int, error) {
		calls++
		return 0, io.EOF
	})
	ctx, cancel := context.WithCancel(context.Background())
	c := newStdinCanceler(ctx, src)
	cancel()
	time.Sleep(50 * time.Millisecond)

	n, err := c.Read(make([]byte, 8))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected (0, context.Canceled), got (%d, %v)", n, err)
	}
	if calls != 0 {
		t.Fatal("source must not be touched after cancellation")
	}
}

// TestStdinCanceler_NoCloseAfterNormalEOF verifies the happy path: EOF stops
// the watchdog, and a later cancel does not close the caller's reader.
func TestStdinCanceler_NoCloseAfterNormalEOF(t *testing.T) {
	spy := newCloseSpy(strings.NewReader("pcm data"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newStdinCanceler(ctx, spy)

	buf := make([]byte, 32)
	n, err := c.Read(buf)
	if err != nil || n == 0 {
		t.Fatalf("expected data read, got (%d, %v)", n, err)
	}
	// Drain to EOF so the copy contract completes.
	for {
		if _, err := c.Read(buf); err != nil {
			break
		}
	}
	time.Sleep(100 * time.Millisecond) // let the watchdog observe stop
	cancel()
	time.Sleep(100 * time.Millisecond)

	if n := spy.closeCount(); n != 0 {
		t.Fatalf("SDK must not close the reader after normal completion, closes=%d", n)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestOwnedProcess_EarlyChildExitDoesNotCloseUnreadSource(t *testing.T) {
	p := &OwnedProcess{Factory: &fakeFactory{}}
	spy := newCloseSpy(strings.NewReader("remaining data"))
	if err := p.Run(context.Background(), Spec{Name: "fake", Stdin: spy}); err != nil {
		t.Fatal(err)
	}
	if spy.closeCount() != 0 {
		t.Fatal("process closed caller's reader after normal exit")
	}
	data, err := io.ReadAll(spy)
	if err != nil || string(data) != "remaining data" {
		t.Fatalf("caller could not read remaining bytes: %q, %v", data, err)
	}
}
