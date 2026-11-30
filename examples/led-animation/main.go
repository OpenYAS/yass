// Example: LED animation.
//
// Drives the LEDs through the generic hal.LedController API — never
// through a model-specific driver. If the current device has no LED, the
// example reports it and exits cleanly instead of crashing.
//
// Usage:
//
//	go run ./examples/led-animation            # mock device
//	go run ./examples/led-animation -model station-lite   # real device
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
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

	led := inst.HAL().LED()
	if !led.RGBAvailable() {
		fmt.Println("this device has no LED support; nothing to animate")
		return
	}
	fmt.Println("direct color writes:")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Direct color through the HAL.
	if err := led.SetRGB(100, 50, 255); err != nil {
		log.Fatalf("SetRGB: %v", err)
	}
	fmt.Println("  SetRGB(100, 50, 255) — Alice purple")
	time.Sleep(500 * time.Millisecond)

	// 2. Named semantic state through the HAL.
	if err := led.SetState("listening"); err != nil {
		fmt.Printf("  SetState(listening): %v\n", err)
	} else {
		fmt.Println("  SetState(listening)")
	}
	time.Sleep(500 * time.Millisecond)

	// 3. Data-driven animation: a rainbow pulse parsed from .led text.
	// PlayPatternData animates until ctx is done.
	rainbow := `
# rainbow pulse
loop
FF0000 80
FF7F00 80
FFFF00 80
00FF00 80
0000FF 80
4B0082 80
9400D3 80
`
	if err := led.PlayPatternData(ctx, rainbow); err != nil {
		fmt.Printf("  PlayPatternData: %v\n", err)
	} else {
		fmt.Println("  PlayPatternData(rainbow) — animating for 3s")
		<-ctx.Done()
		fmt.Println("  animation cancelled by context")
	}

	// 4. Firmware patterns, if the model provides them.
	if !inst.Has(capability.FeatureLEDPatterns) || !led.PatternAvailable() {
		fmt.Println("firmware patterns: not available on this model")
	} else if err := led.PlayPattern("volume"); err != nil {
		fmt.Printf("  firmware pattern: %v\n", err)
	} else {
		fmt.Println("  firmware pattern 'volume' started")
	}

	// 5. Stop restores the off state.
	if err := led.Stop(); err != nil {
		log.Fatalf("Stop: %v", err)
	}
	fmt.Println("LED stopped")
}
