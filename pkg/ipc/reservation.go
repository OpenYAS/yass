package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func validateOptions(opts Options) error {
	if opts.SocketPath == "" {
		return errors.New("socket path is required")
	}
	if opts.MasterToken == "" {
		return errors.New("master token is required")
	}
	if len(opts.SocketPath) > 100 {
		return errors.New("socket path is too long")
	}
	return nil
}

// SocketReservation exclusively owns a bound, not-yet-served local socket.
// Reserve it before initializing hardware. Close releases an unused reservation.
// A successful Gateway call transfers ownership to that gateway.
type SocketReservation struct {
	mu      sync.Mutex
	opts    Options
	ln      net.Listener
	file    os.FileInfo
	closed  bool
	claimed bool
}

// ReserveSocket validates options and atomically binds the socket. It never
// removes an existing path, including stale sockets and regular files.
func ReserveSocket(opts Options) (*SocketReservation, error) {
	if err := validateOptions(opts); err != nil {
		return nil, err
	}
	dir := filepath.Dir(opts.SocketPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: opts.SocketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("reserve socket: %w", err)
	}
	// Only unlink a path whose identity still matches our bound socket.
	ln.SetUnlinkOnClose(false)
	r := &SocketReservation{opts: opts, ln: ln}
	r.file, err = os.Lstat(opts.SocketPath)
	if err == nil {
		err = os.Chmod(opts.SocketPath, 0600)
	}
	if err != nil {
		_ = r.Close()
		return nil, err
	}
	return r, nil
}

// Gateway builds a server over this reservation, transferring its ownership.
// The listener accepts HTTP only after Gateway.Start is called.
func (r *SocketReservation) Gateway(h hal.StationHAL, caps capability.Device) (*Gateway, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.claimed {
		return nil, errors.New("socket reservation is unavailable")
	}
	g, err := NewGateway(h, caps, r.opts)
	if err != nil {
		return nil, err
	}
	r.claimed = true
	g.reservation = r
	return g, nil
}

// Close releases an unused reservation. After transfer, only Gateway.Close
// releases it, so a caller's deferred Close cannot interrupt the server.
func (r *SocketReservation) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.claimed {
		return nil
	}
	return r.closeLocked()
}

func (r *SocketReservation) release() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closeLocked()
}

func (r *SocketReservation) closeLocked() error {
	if r.closed {
		return nil
	}
	r.closed = true
	err := r.ln.Close()
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	if current, statErr := os.Lstat(r.opts.SocketPath); statErr == nil && r.file != nil && os.SameFile(r.file, current) {
		err = errors.Join(err, os.Remove(r.opts.SocketPath))
	}
	return err
}
