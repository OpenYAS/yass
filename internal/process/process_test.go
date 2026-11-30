package process

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// fakeProcess records lifecycle calls.
type fakeProcess struct {
	startErr error
	waitErr  error
}

func (f *fakeProcess) Start() error { return f.startErr }
func (f *fakeProcess) Wait() error  { return f.waitErr }

type fakeFactory struct {
	startErr error
	procs    []*fakeProcess
	ctxs     []context.Context
}

func (f *fakeFactory) New(ctx context.Context, _ Spec) Process {
	p := &fakeProcess{startErr: f.startErr}
	f.procs = append(f.procs, p)
	f.ctxs = append(f.ctxs, ctx)
	return p
}

func TestOwnedProcess_RunCompletes(t *testing.T) {
	p := &OwnedProcess{}
	if isWindows() {
		err := p.Run(context.Background(), Spec{Name: "cmd", Args: []string{"/c", "exit", "0"}})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return
	}
	if err := p.Run(context.Background(), Spec{Name: "true"}); err != nil {
		t.Fatalf("run: %v", err)
	}
}

func isWindows() bool {
	_, err := exec.LookPath("cmd")
	return err == nil
}

func TestOwnedProcess_StartStopJoinsChild(t *testing.T) {
	f := &fakeFactory{}
	p := &OwnedProcess{Factory: f}
	if err := p.Start(context.Background(), Spec{Name: "fake"}); err != nil {
		t.Fatal(err)
	}
	if len(f.procs) != 1 {
		t.Fatalf("expected one process, got %d", len(f.procs))
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	// The child's context must be cancelled by Stop.
	select {
	case <-f.ctxs[0].Done():
	default:
		t.Fatal("child context not cancelled")
	}
	// Second Stop is a no-op.
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestOwnedProcess_NewStartCancelsPrevious(t *testing.T) {
	f := &fakeFactory{}
	p := &OwnedProcess{Factory: f}
	_ = p.Start(context.Background(), Spec{Name: "a"})
	_ = p.Start(context.Background(), Spec{Name: "b"})
	select {
	case <-f.ctxs[0].Done():
	default:
		t.Fatal("first child context not cancelled by second start")
	}
}

func TestOwnedProcess_StartFailsNoLeak(t *testing.T) {
	f := &fakeFactory{startErr: errors.New("boom")}
	p := &OwnedProcess{Factory: f}
	if err := p.Start(context.Background(), Spec{Name: "boom"}); err == nil {
		t.Fatal("expected start error")
	}
	// Starting again after failure must work.
	f.startErr = nil
	if err := p.Start(context.Background(), Spec{Name: "ok"}); err != nil {
		t.Fatal(err)
	}
	_ = p.Stop()
}

func TestOwnedProcess_RespectsDeadline(t *testing.T) {
	f := &fakeFactory{}
	p := &OwnedProcess{Factory: f}
	err := p.Start(context.Background(), Spec{Name: "fake", Timeout: time.Nanosecond})
	if err != nil && err != context.DeadlineExceeded {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPipeCloser_ThreadSafety(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closer := &PipeCloser{
		Pipe:   io.NopCloser(new(emptyReader)),
		Cancel: cancel,
	}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = closer.Close()
		}()
	}
	wg.Wait()

	if ctx.Err() != context.Canceled {
		t.Fatal("expected cancel func to be invoked")
	}
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, io.EOF }

// delayedProcess keeps Wait blocked after cancellation, modeling a child
// that takes time to tear down its descriptors and exit.
type delayedProcess struct {
	release chan struct{}
	waits   chan struct{}
	once    sync.Once
}

func (*delayedProcess) Start() error  { return nil }
func (p *delayedProcess) Wait() error { p.once.Do(func() { close(p.waits) }); <-p.release; return nil }

type delayedFactory struct {
	child *delayedProcess
	ctx   context.Context
}

func (f *delayedFactory) New(ctx context.Context, _ Spec) Process { f.ctx = ctx; return f.child }
func TestOwnedProcessConcurrentStopWaitsForDelayedWait(t *testing.T) {
	child := &delayedProcess{release: make(chan struct{}), waits: make(chan struct{})}
	f := &delayedFactory{child: child}
	p := &OwnedProcess{Factory: f}
	if err := p.Start(context.Background(), Spec{Name: "fake"}); err != nil {
		t.Fatal(err)
	}
	<-child.waits
	done := make(chan struct{}, 4)
	for j := 0; j < 4; j++ {
		go func() { p.Stop(); done <- struct{}{} }()
	}
	<-f.ctx.Done()
	select {
	case <-done:
		t.Fatal("Stop did not join delayed Wait")
	case <-time.After(20 * time.Millisecond):
	}
	close(child.release)
	for j := 0; j < 4; j++ {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("Stop stuck")
		}
	}
}
func TestOwnedProcessReplacementJoinsDelayedWait(t *testing.T) {
	child := &delayedProcess{release: make(chan struct{}), waits: make(chan struct{})}
	f := &delayedFactory{child: child}
	p := &OwnedProcess{Factory: f}
	if err := p.Start(context.Background(), Spec{Name: "first"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p.Start(context.Background(), Spec{Name: "replacement"}) }()
	<-f.ctx.Done()
	select {
	case <-done:
		t.Fatal("replacement did not join previous Wait")
	case <-time.After(20 * time.Millisecond):
	}
	close(child.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("replacement stuck")
	}
	p.Stop()
}
