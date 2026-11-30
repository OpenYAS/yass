// Example: audio, mute and display control through YASS.
//
// Demonstrates standalone use of YASS without OpenQuasar: opens the device
// HAL (mock by default), inspects audio/display capabilities, reads/adjusts
// volume, checks hardware mute and renders text on any available display.
//
// Usage:
//
//	go run ./examples/audio-display
//	go run ./examples/audio-display -mock=false -model station-3
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
)

func main() {
	log.SetFlags(0)
	model := flag.String("model", "", "force station model (omit for auto-detection)")
	mock := flag.Bool("mock", true, "use the mock device")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	inst, err := yass.OpenContext(ctx, yass.Options{Mock: *mock, Model: *model})
	if err != nil {
		log.Fatalf("open device: %v", err)
	}
	defer func() { _ = inst.Close() }()

	caps := inst.Capabilities()
	fmt.Printf("Opened %s (%s)\n", caps.Name, caps.Model)

	audio := inst.HAL().Audio()
	if vol, err := audio.Volume(); err == nil {
		fmt.Printf("Current volume: %d%%\n", vol)
		_ = audio.SetVolume(vol)
	} else {
		fmt.Printf("Volume unavailable: %v\n", err)
	}

	if muted, err := audio.IsMuted(); err == nil {
		fmt.Printf("Hardware speaker mute: %v\n", muted)
		if err := audio.SetMuted(!muted); err == nil {
			_ = audio.SetMuted(muted)
			fmt.Println("Hardware speaker mute toggle: OK (restored)")
		} else {
			fmt.Printf("Hardware speaker SetMuted: %v\n", err)
		}
	} else if errors.Is(err, hal.ErrUnsupported) {
		fmt.Println("Hardware speaker mute: unsupported on this model")
	}

	if audio.CaptureAvailable() {
		capCtx, capCancel := context.WithTimeout(ctx, 300*time.Millisecond)
		rc, err := audio.StartCapture(capCtx, 16000, 1)
		if err == nil {
			var buf [3200]byte
			n, _ := io.ReadFull(rc, buf[:])
			_ = rc.Close()
			fmt.Printf("Audio capture: read %d bytes (16 kHz mono)\n", n)
		} else {
			fmt.Printf("Audio capture: %v\n", err)
		}
		capCancel()
	} else {
		fmt.Println("Audio capture: unavailable")
	}

	if mc, ok := audio.(hal.MultichannelAudioController); ok {
		info := mc.NativeStreamInfo()
		fmt.Printf("Raw mic stream: %d Hz, %d ch (%s), AEC=%v\n",
			info.SampleRate, info.Channels, info.Layout, mc.AECReferenceAvailable())
	}

	if addr, ok := inst.HAL().LED().(hal.AddressableLED); ok {
		fmt.Printf("Addressable LEDs: %d px\n", addr.LEDCount())
	}

	disp := inst.HAL().Display()
	if disp.IsAvailable() {
		if err := disp.SetText("12:34"); err != nil {
			fmt.Printf("Display SetText error: %v\n", err)
		} else {
			fmt.Println("Display updated to 12:34")
			_ = disp.Clear()
		}
	} else {
		fmt.Println("Display: not available on this host/model")
	}

	if audio.PlaybackAvailable() {
		_ = audio.PlayChime(ctx, "activation")
	}
}
