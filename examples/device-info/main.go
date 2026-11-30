// Example: device info.
//
// Opens the device (mock by default) and prints the model identity and
// every verified capability. Demonstrates the in-process library style:
// the application never touches drivers directly, only the HAL facade
// and the capability descriptor.
//
// Usage:
//
//	go run ./examples/device-info            # mock device
//	go run ./examples/device-info -model station-midi   # real device or forced model
package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func main() {
	log.SetFlags(0)
	model := flag.String("model", "", "force station model (omit for detection)")
	mock := flag.Bool("mock", true, "use the mock device")
	flag.Parse()

	opts := yass.Options{Mock: *mock, Model: *model}
	inst, err := yass.Open(opts)
	if err != nil {
		log.Fatalf("open device: %v", err)
	}
	defer func() { _ = inst.Close() }()

	caps := inst.Capabilities()
	fmt.Printf("Device:   %s\n", caps.Name)
	fmt.Printf("Model:    %s\n", caps.Model)
	fmt.Printf("Platform: %s\n", caps.Platform)
	fmt.Printf("API:      %s\n", caps.APIVersion)
	if caps.Topology.RingLEDs > 0 {
		fmt.Printf("Topology: ring=%d LEDs", caps.Topology.RingLEDs)
		if caps.Topology.LogoLEDs > 0 {
			fmt.Printf(", logo=%d LEDs", caps.Topology.LogoLEDs)
		}
		if caps.Topology.HasClock {
			fmt.Print(", clock display")
		}
		fmt.Println()
	}

	fmt.Println("Capabilities:")
	for _, f := range caps.Features {
		fmt.Printf("  - %s\n", f)
	}

	// Per-subsystem availability comes from the HAL, which reports what
	// the driver can actually do on this model.
	fmt.Println("Subsystems:")
	led := inst.HAL().LED()
	fmt.Printf("  led.rgb:      %v\n", caps.Has(capability.FeatureLEDRGB) && led.RGBAvailable())
	if addr, ok := led.(hal.AddressableLED); ok {
		fmt.Printf("  led.pixels:   %d\n", addr.LEDCount())
	}
	fmt.Printf("  led.patterns: %v\n", caps.Has(capability.FeatureLEDPatterns) && led.PatternAvailable())
	aud := inst.HAL().Audio()
	fmt.Printf("  audio.playback: %v\n", aud.PlaybackAvailable())
	fmt.Printf("  audio.capture:  %v\n", aud.CaptureAvailable())
	if mc, ok := aud.(hal.MultichannelAudioController); ok {
		info := mc.NativeStreamInfo()
		fmt.Printf("  audio.raw:      %d Hz, %d ch (%s), aec=%v\n",
			info.SampleRate, info.Channels, info.Layout, mc.AECReferenceAvailable())
	}
	if _, muteErr := aud.IsMuted(); muteErr != hal.ErrUnsupported {
		fmt.Println("  audio.mute:     true")
	} else {
		fmt.Println("  audio.mute:     false")
	}
	fmt.Printf("  display:      %v\n", inst.HAL().Display().IsAvailable())

	stats, err := inst.HAL().System().Stats()
	if err != nil {
		fmt.Printf("  system stats: unavailable (%v)\n", err)
	} else {
		fmt.Printf("System:   %s/%s, %d CPUs\n", stats.OS, stats.CPUArch, stats.NumCPU)
	}

	// A feature that is not implemented on this model must be reported,
	// never crash.
	if !inst.HAL().Display().IsAvailable() {
		fmt.Fprintln(os.Stderr, "note: this model has no usable display; display calls would return ErrUnsupported")
	}
}
