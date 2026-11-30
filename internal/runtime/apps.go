// Package runtime wires the daemon: hardware detection, HAL, capability
// descriptor, event bus, plugin manager, IPC gateway and the external
// application supervisor.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/ipc"
)

// Manifest describes one external application. Applications are separate
// processes that talk to the daemon over the IPC socket; the manifest
// declares the binary, arguments and the permissions the app token
// receives.
type Manifest struct {
	ID          string   `json:"id"`
	Version     string   `json:"version,omitempty"`
	Binary      string   `json:"binary"`
	Args        []string `json:"args,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	// Restart controls crash supervision. OnCrash restarts a crashed app
	// up to MaxRestarts times with BackoffMs delay between attempts.
	Restart struct {
		OnCrash     bool `json:"on_crash"`
		MaxRestarts int  `json:"max_restarts,omitempty"`
		BackoffMs   int  `json:"backoff_ms,omitempty"`
	} `json:"restart"`
}

var manifestPerm = map[string]ipc.Permission{
	"led":              ipc.PermLEDWrite,
	"audio":            ipc.PermAudioWrite,
	"display":          ipc.PermDisplayWrite,
	"events.subscribe": ipc.PermEventsSubscribe,
	// Feature-style aliases for finer grants.
	"led.write":     ipc.PermLEDWrite,
	"audio.write":   ipc.PermAudioWrite,
	"display.write": ipc.PermDisplayWrite,
}

// Validate checks a manifest without launching its binary or touching hardware.
func (m *Manifest) Validate() error { return m.validate() }

func (m *Manifest) validate() error {
	if m.ID == "" {
		return errors.New("app id is required")
	}
	if !validAppID(m.ID) {
		return fmt.Errorf("app id %q must match [a-zA-Z0-9_-]{1,64}", m.ID)
	}
	if m.Binary == "" {
		return fmt.Errorf("app %q: binary is required", m.ID)
	}
	if m.Restart.MaxRestarts < 0 || m.Restart.BackoffMs < 0 || m.Restart.BackoffMs > 86_400_000 {
		return fmt.Errorf("app %q: invalid restart limits", m.ID)
	}
	for _, p := range m.Permissions {
		if _, ok := manifestPerm[p]; !ok {
			return fmt.Errorf("app %q: unknown permission %q", m.ID, p)
		}
	}
	return nil
}

func validAppID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// permissions maps declared permission names to gateway permissions.
func (m *Manifest) permissions() []ipc.Permission {
	out := make([]ipc.Permission, 0, len(m.Permissions))
	for _, p := range m.Permissions {
		if perm, ok := manifestPerm[p]; ok {
			out = append(out, perm)
		}
	}
	return out
}

// AppState is the runtime status of one managed application.
type AppState struct {
	ID       string `json:"id"`
	Version  string `json:"version,omitempty"`
	Running  bool   `json:"running"`
	Restarts int    `json:"restarts"`
	LastExit string `json:"last_exit,omitempty"`
}

type appProcess struct {
	manifest Manifest
	token    string
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	done     chan struct{}
	restarts int
	lastExit string
	running  bool
}

// Supervisor starts and supervises external applications declared by
// manifests. Apps receive their own token via the YASS_TOKEN environment
// variable and the socket path via YASS_SOCKET.
type Supervisor struct {
	mu      sync.Mutex
	ctx     context.Context
	lg      *log.Logger
	gateway *ipc.Gateway
	bus     *events.Bus
	apps    map[string]*appProcess
}

// NewSupervisor creates the supervisor; gateway and bus must be non-nil.
func NewSupervisor(ctx context.Context, gateway *ipc.Gateway, bus *events.Bus, lg *log.Logger) (*Supervisor, error) {
	if gateway == nil || bus == nil {
		return nil, errors.New("gateway and bus are required")
	}
	if lg == nil {
		lg = log.Default()
	}
	return &Supervisor{ctx: ctx, lg: lg, gateway: gateway, bus: bus, apps: make(map[string]*appProcess)}, nil
}

// Start launches an application process. The manifest is validated; a
// unique per-app token is registered with the gateway.
func (s *Supervisor) Start(m Manifest) error {
	if err := m.validate(); err != nil {
		return err
	}
	// Resolve the binary through PATH when it has no separator.
	bin := m.Binary
	if _, err := os.Stat(bin); err != nil {
		resolved, lookErr := exec.LookPath(bin)
		if lookErr != nil {
			return fmt.Errorf("app %q: binary not found: %s", m.ID, bin)
		}
		bin = resolved
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.apps[m.ID]; ok {
		return fmt.Errorf("app %q is already registered", m.ID)
	}
	if s.ctx.Err() != nil {
		return errors.New("supervisor is shut down")
	}

	token, err := newToken()
	if err != nil {
		return err
	}
	s.gateway.RegisterToken(token, m.permissions())

	ap := &appProcess{manifest: m, token: token}
	s.apps[m.ID] = ap
	if err := s.launch(ap, bin); err != nil {
		s.gateway.RevokeToken(token)
		delete(s.apps, m.ID)
		return fmt.Errorf("app %q: start: %w", m.ID, err)
	}
	return nil
}

// launch starts one process and its supervision goroutine.
// The caller holds s.mu.
func (s *Supervisor) launch(ap *appProcess, bin string) error {
	procCtx, cancel := context.WithCancel(s.ctx)
	cmd := exec.CommandContext(procCtx, bin, ap.manifest.Args...)
	cmd.Env = append(os.Environ(),
		"YASS_SOCKET="+s.gateway.SocketPath(),
		"YASS_TOKEN="+ap.token,
		"YASS_APP_ID="+ap.manifest.ID,
	)
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	ap.cmd = cmd
	ap.cancel = cancel
	ap.done = make(chan struct{})
	ap.running = true
	s.lg.Printf("[apps] %s started (pid %d)", ap.manifest.ID, cmd.Process.Pid)
	s.bus.Publish(events.Event{Type: events.TypeAppStarted, Source: ap.manifest.ID, Data: ap.manifest.Version})

	done := ap.done
	go func() {
		waitErr := cmd.Wait()
		close(done)
		// Classify the exit BEFORE cancelling the context: a canceled
		// context means we stopped the process ourselves, which is not
		// a crash.
		crashed := waitErr != nil && procCtx.Err() == nil
		cancel()

		s.mu.Lock()
		restart := crashed && ap.manifest.Restart.OnCrash &&
			(ap.manifest.Restart.MaxRestarts <= 0 || ap.restarts < ap.manifest.Restart.MaxRestarts)
		ap.restarts++
		ap.lastExit = exitString(waitErr)
		ap.running = false
		if !restart {
			// The token is only kept for a pending restart.
			s.gateway.RevokeToken(ap.token)
		}
		s.mu.Unlock()

		if crashed {
			s.bus.Publish(events.Event{Type: events.TypeAppCrashed, Source: ap.manifest.ID, Data: exitString(waitErr)})
			s.lg.Printf("[apps] %s crashed: %v", ap.manifest.ID, waitErr)
		} else {
			s.bus.Publish(events.Event{Type: events.TypeAppStopped, Source: ap.manifest.ID, Data: exitString(waitErr)})
			s.lg.Printf("[apps] %s exited: %v", ap.manifest.ID, waitErr)
		}

		if restart {
			backoff := time.Duration(ap.manifest.Restart.BackoffMs) * time.Millisecond
			if backoff <= 0 {
				backoff = time.Second
			}
			select {
			case <-time.After(backoff):
			case <-s.ctx.Done():
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if current, ok := s.apps[ap.manifest.ID]; !ok || current != ap || s.ctx.Err() != nil {
				return
			}
			if err := s.launch(ap, bin); err != nil {
				s.lg.Printf("[apps] %s restart failed: %v", ap.manifest.ID, err)
				s.gateway.RevokeToken(ap.token)
			}
		}
	}()
	return nil
}

func exitString(err error) string {
	if err == nil {
		return "exit status 0"
	}
	return err.Error()
}

// Stop terminates one application and unregisters it.
func (s *Supervisor) Stop(id string) error {
	s.mu.Lock()
	ap, ok := s.apps[id]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("app %q is not registered", id)
	}
	delete(s.apps, id)
	cancel := ap.cancel
	done := ap.done
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	s.gateway.RevokeToken(ap.token)
	return nil
}

// StopAll terminates every application.
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.apps))
	for id := range s.apps {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		_ = s.Stop(id)
	}
}

// List reports the current state of all managed applications.
func (s *Supervisor) List() []AppState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AppState, 0, len(s.apps))
	for id, ap := range s.apps {
		out = append(out, AppState{
			ID:       id,
			Version:  ap.manifest.Version,
			Running:  ap.running,
			Restarts: ap.restarts,
			LastExit: ap.lastExit,
		})
	}
	return out
}

func newToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
