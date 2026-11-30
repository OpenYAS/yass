package runtime

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/ipc"
)

type countedInput struct {
	hal.InputController
	reads atomic.Int32
}

func (i *countedInput) Events() <-chan hal.InputEvent {
	i.reads.Add(1)
	return i.InputController.Events()
}

type fakeStation struct {
	platform.Station
	input         *countedInput
	inits, closes atomic.Int32
	initErr       error
}

func newFakeStation() *fakeStation {
	st := platform.NewMockStation()
	return &fakeStation{Station: st, input: &countedInput{InputController: st.Input()}}
}
func (s *fakeStation) Input() hal.InputController { return s.input }
func (s *fakeStation) Init(ctx context.Context) error {
	s.inits.Add(1)
	if s.initErr != nil {
		return s.initErr
	}
	return s.Station.Init(ctx)
}
func (s *fakeStation) Close() error { s.closes.Add(1); return s.Station.Close() }

func TestReservationBeforeInitAndNoLosingClose(t *testing.T) {
	opts := testOptions(t)
	first := newFakeStation()
	d, err := newWithStation(opts, first)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// New reserves even before Start, and a loser must not mutate hardware.
	loser := newFakeStation()
	if _, err := newWithStation(opts, loser); err == nil {
		t.Fatal("second constructor acquired socket")
	}
	if loser.inits.Load() != 0 || loser.closes.Load() != 0 {
		t.Fatalf("loser touched hardware: init=%d close=%d", loser.inits.Load(), loser.closes.Load())
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := ipc.Dial(opts.SocketPath, opts.MasterToken).Device(context.Background()); err != nil {
		t.Fatalf("loser damaged winner: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if first.inits.Load() != 1 || first.closes.Load() != 1 {
		t.Fatalf("init=%d close=%d", first.inits.Load(), first.closes.Load())
	}
	if err := d.Start(); err == nil {
		t.Fatal("closed daemon restarted")
	}
}

func TestInvalidOptionsNeverInitOrClose(t *testing.T) {
	for _, opts := range []Options{{SocketPath: "", MasterToken: "x"}, {SocketPath: "x"}, {SocketPath: strings.Repeat("x", 101), MasterToken: "x"}} {
		st := newFakeStation()
		if _, err := newWithStation(opts, st); err == nil {
			t.Fatal("accepted invalid options")
		}
		if st.inits.Load() != 0 || st.closes.Load() != 0 {
			t.Fatal("invalid options touched station")
		}
	}
}

func TestInitFailureReleasesReservation(t *testing.T) {
	opts := testOptions(t)
	st := newFakeStation()
	st.initErr = errors.New("injected init failure")
	if _, err := newWithStation(opts, st); !errors.Is(err, st.initErr) {
		t.Fatalf("init error: %v", err)
	}
	if st.closes.Load() != 1 {
		t.Fatal("partial init not cleaned")
	}
	d, err := newWithStation(opts, newFakeStation())
	if err != nil {
		t.Fatalf("reservation leaked: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDaemonSingleRawReaderAndInputFanout(t *testing.T) {
	st := newFakeStation()
	d, err := newWithStation(testOptions(t), st)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sub, err := d.Events().Subscribe(ctx, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	local, err := d.hub.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	ch, errs := ipc.Dial(d.Gateway().SocketPath(), d.opts.MasterToken).Events(ctx)
	select {
	case ev := <-ch:
		if ev.Type != "hello" {
			t.Fatalf("hello: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("no hello")
	}
	st.input.InputController.(*hal.MockInputController).Emit(hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true})
	select {
	case <-local.Events:
	case <-ctx.Done():
		t.Fatal("hub missed event")
	}
	select {
	case ev := <-sub.Events:
		if ev.Type != events.TypeButton {
			t.Fatalf("bus: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("bus missed event")
	}
	select {
	case ev := <-ch:
		if ev.Type != events.TypeButton {
			t.Fatalf("stream: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("IPC missed event")
	}
	if st.input.reads.Load() != 1 {
		t.Fatalf("raw readers=%d", st.input.reads.Load())
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("event channel still open")
		}
	case <-time.After(time.Second):
		t.Fatal("open stream blocked shutdown")
	}
	select {
	case err, ok := <-errs:
		if ok {
			t.Fatalf("normal shutdown error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("error channel not closed")
	}
}
