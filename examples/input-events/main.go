// Example: input events.
//
// Subscribes to hardware button events through the input hub, prints
// them, and unsubscribes cleanly on Ctrl+C. On the mock device the
// example also injects a few synthetic events so the output is visible
// without hardware.
//
// Usage:
//
//	go run ./examples/input-events            # mock device with injected events
//	go run ./examples/input-events -model station-lite   # real device
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os/signal"
	"syscall"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func main() {
	log.SetFlags(0)
	model := flag.String("model", "", "force station model (omit for detection)")
	mock := flag.Bool("mock", true, "use the mock device")
	flag.Parse()

	inst, err := yass.Open(yass.Options{Mock: *mock, Model: *model})
	if err != nil {
		log.Fatalf("open device: %v", err)
	}
	defer func() { _ = inst.Close() }()

	if !inst.Has(capability.FeatureInputBtns) {
		fmt.Println("this model reports no button support; events will be empty")
	}

	// The hub fans the raw stream out to any number of subscribers and
	// disconnects slow ones instead of blocking the hardware reader.
	hub := inst.InputHub()
	sub, err := hub.Subscribe(context.Background())
	if err != nil {
		log.Fatalf("subscribe: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	fmt.Println("waiting for button events (Ctrl+C to exit)")
	if *mock {
		go injectMockEvents(inst)
	}

	for {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				// The subscription ended: overflow or shutdown.
				fmt.Printf("subscription ended: %v\n", sub.Err())
				return
			}
			fmt.Printf("button=%s pressed=%v delta=%d\n", ev.Button, ev.Pressed, ev.Delta)
		case <-ctx.Done():
			// Graceful unsubscribe before shutting the device down.
			sub.Close()
			fmt.Println("unsubscribed, exiting")
			return
		}
	}
}

// injectMockEvents feeds synthetic button events on the mock input
// controller so the example shows live output.
func injectMockEvents(inst *yass.Instance) {
	mock, ok := inst.HAL().Input().(*hal.MockInputController)
	if !ok {
		return
	}
	sequence := []hal.InputEvent{
		{Button: hal.ButtonVolumeUp, Pressed: true},
		{Button: hal.ButtonVolumeUp, Pressed: false},
		{Button: hal.ButtonVolumeDown, Pressed: true},
		{Button: hal.ButtonVolumeDown, Pressed: false},
		{Button: hal.ButtonPlayPause, Pressed: true},
		{Button: hal.ButtonMicMute, Pressed: true},
	}
	for _, ev := range sequence {
		mock.Emit(ev)
		time.Sleep(300 * time.Millisecond)
	}
}
