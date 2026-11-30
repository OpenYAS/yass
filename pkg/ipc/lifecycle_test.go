package ipc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
)

func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "yl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func TestMissingOrClosedBusReturns503BeforeHello(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint(closed), func(t *testing.T) {
			g, err := NewGateway(hal.NewMockStationHAL("", "", ""), capability.Device{}, Options{SocketPath: shortSocket(t), MasterToken: testToken})
			if err != nil {
				t.Fatal(err)
			}
			defer g.Close(context.Background())
			if closed {
				bus := events.NewBus(context.Background())
				bus.Close()
				g.AttachBus(bus)
			}
			if err := g.Start(); err != nil {
				t.Fatal(err)
			}
			resp, err := testClient(g.SocketPath()).do(context.Background(), "GET", "/v1/events", "")
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 503 || strings.Contains(string(body), "hello") || strings.Contains(resp.Header.Get("Content-Type"), "ndjson") {
				t.Fatalf("status=%d body=%q", resp.StatusCode, body)
			}
		})
	}
}

func TestReservationTransferAndCloseIsTerminal(t *testing.T) {
	socket := shortSocket(t)
	r, err := ReserveSocket(Options{SocketPath: socket, MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := ReserveSocket(Options{SocketPath: socket, MasterToken: testToken}); err == nil {
		t.Fatal("duplicate reservation")
	}
	h := hal.NewMockStationHAL("", "", "")
	g, err := r.Gateway(h, capability.Device{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Gateway(h, capability.Device{}); err == nil {
		t.Fatal("reservation reused")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	} // transferred, cannot close gateway
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := testClient(socket).Device(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.IsClosed() {
		t.Fatal("gateway closed borrowed HAL")
	}
	if err := g.Start(); err == nil {
		t.Fatal("restarted closed gateway")
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket leaked: %v", err)
	}
	g2, err := NewGateway(h, capability.Device{}, Options{SocketPath: socket, MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	g2.Close(context.Background())
	if err := g2.Start(); err == nil {
		t.Fatal("Close before Start is not terminal")
	}
}

func TestReservationNeverUnlinksOtherPaths(t *testing.T) {
	socket := shortSocket(t)
	if err := os.WriteFile(socket, []byte("owned by another process"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReserveSocket(Options{SocketPath: socket, MasterToken: testToken}); err == nil {
		t.Fatal("reserved regular file")
	}
	b, err := os.ReadFile(socket)
	if err != nil || string(b) != "owned by another process" {
		t.Fatalf("changed existing file: %q %v", b, err)
	}
}

func TestOpenStreamShutdownClosesBothClientChannels(t *testing.T) {
	g, h, socket := newTestGateway(t)
	out, errs := testClient(socket).Events(context.Background())
	select {
	case ev := <-out:
		if ev.Type != "hello" {
			t.Fatal(ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no hello")
	}
	start := time.Now()
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("open stream delayed shutdown")
	}
	assertStreamClosed(t, out, errs, false)
	if h.IsClosed() {
		t.Fatal("borrowed HAL closed")
	}
}

func assertStreamClosed(t *testing.T, out <-chan Event, errs <-chan error, wantError bool) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	gotError := false
	for out != nil || errs != nil {
		select {
		case _, ok := <-out:
			if !ok {
				out = nil
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
			} else if err != nil {
				gotError = true
			}
		case <-timer.C:
			t.Fatal("stream channels did not close")
		}
	}
	if gotError != wantError {
		t.Fatalf("error received=%v want=%v", gotError, wantError)
	}
}

func TestClientStreamClosesAllPaths(t *testing.T) {
	_, _, socket := newTestGateway(t)
	out, errs := Dial(socket, "wrong").Events(context.Background())
	assertStreamClosed(t, out, errs, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, errs = testClient(socket).Events(ctx)
	assertStreamClosed(t, out, errs, false)
	out, errs = testClient(shortSocket(t)).Events(context.Background())
	assertStreamClosed(t, out, errs, true)
	ctx, cancel = context.WithCancel(context.Background())
	out, errs = testClient(socket).Events(ctx)
	select {
	case <-out:
	case <-time.After(time.Second):
		t.Fatal("no hello")
	}
	cancel()
	assertStreamClosed(t, out, errs, false)
}

func TestClientStreamOutlivesOrdinaryResponseTimeout(t *testing.T) {
	g, _, socket := newTestGateway(t)
	c := testClient(socket)
	if c.streamHC.Timeout != 0 {
		t.Fatal("whole-response timeout on event client")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 13*time.Second)
	defer cancel()
	out, errs := c.Events(ctx)
	select {
	case ev := <-out:
		if ev.Type != "hello" {
			t.Fatal(ev)
		}
	case <-ctx.Done():
		t.Fatal("no hello")
	}
	// Exercise an actual stream beyond the former ten-second client timeout.
	time.Sleep(10*time.Second + 100*time.Millisecond)
	g.eventBus.Publish(events.Event{Type: "still.alive"})
	select {
	case ev, ok := <-out:
		if !ok || ev.Type != "still.alive" {
			t.Fatalf("stream ended early: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("stream expired")
	}
	cancel()
	assertStreamClosed(t, out, errs, false)
}

type contextLED struct {
	hal.LedController
	accepted chan context.Context
}

func (l *contextLED) PlayPatternData(ctx context.Context, data string) error {
	err := l.LedController.PlayPatternData(ctx, data)
	l.accepted <- ctx
	return err
}

type ledHAL struct {
	hal.StationHAL
	led hal.LedController
}

func (h ledHAL) LED() hal.LedController { return h.led }

func TestGatewayPatternLifetimeUsesRealAnimator(t *testing.T) {
	st := platform.NewMockStation()
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := platform.NewHAL(st, nil)
	defer h.Close()
	recorder := &contextLED{LedController: h.LED(), accepted: make(chan context.Context, 1)}
	g, err := NewGateway(ledHAL{StationHAL: h, led: recorder}, st.Capabilities(), Options{SocketPath: shortSocket(t), MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(context.Background())
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	c := testClient(g.SocketPath())
	if err := c.PlayPatternData(context.Background(), "loop\nFF0000 20\n00FF00 20\n"); err != nil {
		t.Fatal(err)
	}
	acceptedCtx := <-recorder.accepted
	if acceptedCtx.Err() != nil {
		t.Fatal("HTTP response canceled accepted animation")
	}
	type mockProvider interface{ MockHAL() hal.StationHAL }
	mockLED := st.(mockProvider).MockHAL().LED().(*hal.MockLedController)
	seenRed, seenGreen := false, false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		r, gg, _ := mockLED.GetRGB()
		seenRed = seenRed || r == 255
		seenGreen = seenGreen || gg == 255
		if seenRed && seenGreen {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !seenRed || !seenGreen {
		t.Fatal("real animator stopped when HTTP request returned 204")
	}
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-acceptedCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("gateway did not cancel animation lifetime")
	}
	// Close cancels the lifetime, but does not own/close the borrowed facade.
	// A direct HAL animation must still obey its own caller's context.
	ctx, cancel := context.WithCancel(context.Background())
	if err := h.LED().PlayPatternData(ctx, "loop\n0000FF 10\n"); err != nil {
		t.Fatal(err)
	}
	cancel()
}

type deadlineWriter struct {
	*httptest.ResponseRecorder
	mu     sync.Mutex
	writes []time.Time
	read   time.Time
	hello  chan struct{}
	once   sync.Once
}

func (w *deadlineWriter) SetWriteDeadline(d time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, d)
	return nil
}
func (w *deadlineWriter) SetReadDeadline(d time.Time) error { w.read = d; return nil }
func (w *deadlineWriter) Flush()                            { w.ResponseRecorder.Flush(); w.once.Do(func() { close(w.hello) }) }

func TestStreamRefreshesWriteDeadline(t *testing.T) {
	g, _, _ := newTestGateway(t)
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder(), hello: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest("GET", "/v1/events", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { defer close(done); g.eventsStream(w, r) }()
	select {
	case <-w.hello:
	case <-time.After(time.Second):
		t.Fatal("no hello")
	}
	// Separate deadlines even on Windows' coarser wall-clock ticks.
	time.Sleep(25 * time.Millisecond)
	g.eventBus.Publish(events.Event{Type: "test"})
	deadline := time.Now().Add(time.Second)
	for {
		w.mu.Lock()
		ready := len(w.writes) >= 4 && !w.writes[0].IsZero() && w.writes[1].IsZero() && w.writes[2].After(w.writes[0]) && w.writes[3].IsZero()
		w.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("write deadline not refreshed")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

func TestDecodeBodyDeadlineAndStrictJSON(t *testing.T) {
	for _, body := range []string{`null`, `[]`, `true`, `1`, `{"volume":1} {"volume":2}`, `{"volume":1,"extra":2}`} {
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		var v struct {
			Volume int `json:"volume"`
		}
		if err := decodeBody(w, r, 128, &v); err == nil {
			t.Fatal("accepted invalid body")
		}
		if w.read.IsZero() {
			t.Fatal("body read has no deadline")
		}
	}
}

func TestNullAndAmbiguousRequestsHaveNoSideEffects(t *testing.T) {
	_, h, socket := newTestGateway(t)
	c := testClient(socket)
	if err := c.SetVolume(context.Background(), 73); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRGB(context.Background(), 11, 22, 33); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/audio/volume", "/v1/led/rgb"} {
		resp, err := c.do(context.Background(), "POST", path, "null")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("null %s accepted: %d", path, resp.StatusCode)
		}
	}
	resp, err := c.do(context.Background(), "POST", "/v1/led/pattern", `{"name":"test","data":"loop\\nFF0000 10\\n"}`)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("ambiguous pattern accepted: %d", resp.StatusCode)
	}
	if v, _ := h.Audio().Volume(); v != 73 {
		t.Fatal("null changed volume")
	}
	if r, gg, b := h.LED().(*hal.MockLedController).GetRGB(); r != 11 || gg != 22 || b != 33 {
		t.Fatal("invalid request changed LED")
	}
}

func TestGatewayBoundsGracefulShutdownThenForceCloses(t *testing.T) {
	g, err := NewGateway(hal.NewMockStationHAL("", "", ""), capability.Device{}, Options{SocketPath: shortSocket(t), MasterToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	g.Handle("GET /blocked", func(w http.ResponseWriter, r *http.Request) { close(entered); <-release })
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	defer g.Close(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, _ := testClient(g.SocketPath()).do(context.Background(), "GET", "/blocked", "")
		if resp != nil {
			resp.Body.Close()
		}
	}()
	<-entered
	start := time.Now()
	if err := g.Close(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected forced shutdown: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("unbounded graceful shutdown")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("connection not force closed")
	}
}
