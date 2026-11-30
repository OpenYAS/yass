package eventbridge

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass/pkg/events"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/input"
)

func TestUnexpectedInputEndIsReported(t *testing.T) {
	h := hal.NewMockStationHAL("", "", "")
	defer h.Close()
	hub := input.NewHub(context.Background(), h.Input())
	defer hub.Close()
	bus := events.NewBus(context.Background())
	defer bus.Close()
	var output bytes.Buffer
	b, err := Start(context.Background(), hub, bus, "mock", log.New(&output, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	h.Input().(*hal.MockInputController).Close()
	select {
	case <-b.done:
	case <-time.After(time.Second):
		t.Fatal("bridge did not end with input")
	}
	b.Close()
	if !strings.Contains(output.String(), "stopped unexpectedly for mock") {
		t.Fatalf("missing diagnostic: %q", output.String())
	}
}

func TestSynchronousSubscriptionAndJoinedStop(t *testing.T) {
	h := hal.NewMockStationHAL("", "", "")
	defer h.Close()
	hub := input.NewHub(context.Background(), h.Input())
	defer hub.Close()
	bus := events.NewBus(context.Background())
	defer bus.Close()
	sub, err := bus.Subscribe(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	b, err := Start(context.Background(), hub, bus, "mock", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := hal.InputEvent{Button: hal.ButtonVolumeUp, Pressed: true}
	h.Input().(*hal.MockInputController).Emit(want)
	select {
	case ev := <-sub.Events:
		if ev.Type != events.TypeButton || ev.Source != "mock" || ev.Data != want {
			t.Fatalf("forwarded: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("immediate event missed")
	}
	b.Close()
	b.Close()
	select {
	case <-b.done:
	default:
		t.Fatal("Close did not join")
	}
	h.Input().(*hal.MockInputController).Emit(want)
	select {
	case ev := <-sub.Events:
		t.Fatalf("forwarded after stop: %+v", ev)
	case <-time.After(20 * time.Millisecond):
	}
}
