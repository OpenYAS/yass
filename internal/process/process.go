// Package process provides ownership of external child processes used by
// hardware drivers (audio playback, firmware LED players). OwnedProcess
// serializes Start/Stop and reaps every child it starts.
package process

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

// Process exposes no mutable exec.Cmd fields to concurrent callers.
type Process interface {
	Start() error
	Wait() error
}

// Spec describes one external process launch.
type Spec struct {
	Name string
	Args []string
	Env  []string
	// Stdin is streamed to the child process for the duration of the run.
	//
	// Ownership contract: OwnedProcess takes temporary READ ownership of
	// Stdin while the process runs and never closes it on success or on a
	// natural EOF — closing remains the caller's responsibility. If the
	// owning context is cancelled while a Read on Stdin is blocked and
	// Stdin implements io.Closer, OwnedProcess closes Stdin (at most once)
	// to unblock the pending read; callers must tolerate this Close racing
	// with completion. A Stdin that does not implement io.Closer cannot be
	// interrupted: Run then blocks until the reader unblocks on its own,
	// even after the context is cancelled.
	Stdin   io.Reader
	Timeout time.Duration

	// TerminateGrace gives a Linux child time to release resources on SIGTERM.
	// os/exec sends SIGKILL if the child has not exited within this interval.
	TerminateGrace time.Duration
}

// defaultWaitDelay bounds two failure modes that would otherwise hang
// exec.Cmd.Wait forever: a child that ignores context cancellation, and a
// child that exits but leaves its I/O pipes open. Note that WaitDelay does
// NOT interrupt a Read blocked on a non-closable Stdin — see Spec.Stdin for
// the ownership contract that handles that case.
const defaultWaitDelay = 2 * time.Second

// A Factory must bind process termination to ctx, including after Start
// returns. Tests may substitute a fake factory.
type Factory interface {
	New(ctx context.Context, spec Spec) Process
}

// ExecProcessFactory creates real child processes bound to ctx.
type ExecProcessFactory struct{}

func (ExecProcessFactory) New(ctx context.Context, spec Spec) Process {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Env, cmd.Stdin = spec.Env, spec.Stdin
	cmd.WaitDelay = defaultWaitDelay
	if runtime.GOOS == "linux" && spec.TerminateGrace > 0 {
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = spec.TerminateGrace
	}
	return cmd
}

// stdinCanceler ensures that cancellation of the owning context can interrupt
// a blocking Read on the caller's Stdin reader. os/exec copies Stdin to the
// child in a goroutine and Cmd.Wait joins that goroutine; when the source
// reader blocks forever, Wait blocks forever too — closing the exec-internal
// pipes does not unblock a Read that sits in the caller's reader. The
// watchdog closes the reader (when it implements io.Closer) on cancellation,
// which unblocks the pending Read and lets Wait return.
//
// The watchdog exits on EOF, cancellation, or after the child has been reaped.
type stdinCanceler struct {
	src      io.Reader
	ctx      context.Context
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	mu      sync.Mutex
	reading bool
}

func newStdinCanceler(ctx context.Context, src io.Reader) *stdinCanceler {
	c := &stdinCanceler{src: src, ctx: ctx, stop: make(chan struct{}), done: make(chan struct{})}
	go c.watch()
	return c
}

// finish stops the watchdog. Called when the first Read returns an error
// (including EOF) or when the child exits and its copier has been joined.
func (c *stdinCanceler) finish() { c.stopOnce.Do(func() { close(c.stop) }) }

// watch closes the source on context cancellation to unblock a pending Read.
func (c *stdinCanceler) watch() {
	defer close(c.done)
	select {
	case <-c.stop:
		return
	case <-c.ctx.Done():
	}
	// Prefer a concurrent normal completion over closing the source: if the
	// copy already ended, the caller's reader must stay untouched.
	select {
	case <-c.stop:
		return
	default:
	}
	c.mu.Lock()
	reading := c.reading
	c.mu.Unlock()
	if closer, ok := c.src.(io.Closer); ok && reading {
		_ = closer.Close()
	}
}

func (c *stdinCanceler) Read(p []byte) (int, error) {
	// Checking cancellation and marking the read share the watchdog's lock.
	c.mu.Lock()
	if err := c.ctx.Err(); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	c.reading = true
	c.mu.Unlock()
	n, err := c.src.Read(p)
	c.mu.Lock()
	c.reading = false
	c.mu.Unlock()
	if err != nil {
		c.finish()
	}
	return n, err
}

type processJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // published by closing done
}

// OwnedProcess serializes Start/Stop and reaps every successfully started
// child. A Factory may be supplied before first use; an OwnedProcess must
// not be copied after first use. Stop joins the owned child only; it
// never kills unrelated processes.
type OwnedProcess struct {
	Factory Factory

	mu      sync.Mutex
	current *processJob
}

func (p *OwnedProcess) start(ctx context.Context, spec Spec) (*processJob, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.current != nil {
		p.current.cancel()
		<-p.current.done
		p.current = nil
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var cancel context.CancelFunc
	if spec.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, spec.Timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	factory := p.Factory
	if factory == nil {
		factory = ExecProcessFactory{}
	}
	var stdin *stdinCanceler
	if spec.Stdin != nil {
		stdin = newStdinCanceler(ctx, spec.Stdin)
		spec.Stdin = stdin
	}
	child := factory.New(ctx, spec)
	if err := child.Start(); err != nil {
		cancel()
		if stdin != nil {
			<-stdin.done
		}
		return nil, err
	}
	job := &processJob{cancel: cancel, done: make(chan struct{})}
	p.current = job
	go func() {
		job.err = child.Wait()
		if err := ctx.Err(); err != nil {
			job.err = err
		}
		// Wait joins the child's stdin copier. Disarm the watchdog before
		// internal cancellation so an early child exit never closes the source.
		if stdin != nil {
			stdin.finish()
		}
		cancel()
		if stdin != nil {
			<-stdin.done
		}
		close(job.done)
	}()
	return job, nil
}

// Run starts the process and blocks until it exits.
func (p *OwnedProcess) Run(ctx context.Context, spec Spec) error {
	job, err := p.start(ctx, spec)
	if err != nil {
		return err
	}
	<-job.done
	return job.err
}

// Start launches the process without waiting for it.
func (p *OwnedProcess) Start(ctx context.Context, spec Spec) error {
	_, err := p.start(ctx, spec)
	return err
}

// Stop terminates the current child and waits for it to exit.
func (p *OwnedProcess) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current != nil {
		p.current.cancel()
		<-p.current.done
		p.current = nil
	}
	return nil
}

// PipeCloser joins an external process pipe: closing it cancels the
// bound context, closes the pipe and reaps the child. Close is safe for
// concurrent use and idempotent.
type PipeCloser struct {
	Cmd    *exec.Cmd
	Pipe   io.ReadCloser
	Cancel context.CancelFunc
	Stderr *bytes.Buffer

	once    sync.Once
	waitErr error
}

func (e *PipeCloser) Read(p []byte) (int, error) {
	n, err := e.Pipe.Read(p)
	if err == io.EOF && e.Cmd != nil {
		e.once.Do(func() {
			if e.Cancel != nil {
				e.Cancel()
			}
			_ = e.Pipe.Close()
			e.waitErr = e.Cmd.Wait()
		})
		if e.waitErr != nil {
			errStr := e.waitErr.Error()
			if e.Stderr != nil && e.Stderr.Len() > 0 {
				errStr = e.Stderr.String()
			}
			if strings.Contains(strings.ToLower(errStr), "busy") {
				return n, hal.ErrBusy
			}
			return n, e.waitErr
		}
	}
	return n, err
}

func (e *PipeCloser) Close() error {
	e.once.Do(func() {
		if e.Cancel != nil {
			e.Cancel()
		}
		_ = e.Pipe.Close()
		if e.Cmd != nil {
			e.waitErr = e.Cmd.Wait()
		}
	})
	return nil
}
