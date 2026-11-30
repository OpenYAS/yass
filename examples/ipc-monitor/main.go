// Example: inspect YASS SDK versions, capabilities, and hardware state over IPC.
//
// Starts an in-process mock yassd IPC gateway by default (or dials an existing
// -socket path) and queries /v1/version, /v1/device, /v1/audio/state,
// /v1/display/info, /v1/input/state, and /v1/system/stats using only YASS APIs.
//
// Usage:
//
//	go run ./examples/ipc-monitor
//	go run ./examples/ipc-monitor -socket /tmp/yassd.sock -token <token>
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/ipc"
)

func main() {
	log.SetFlags(0)
	socket := flag.String("socket", "", "existing yassd UNIX socket (empty starts temporary mock daemon)")
	token := flag.String("token", "", "optional bearer token for IPC")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sockPath := *socket
	if sockPath == "" {
		dir, err := os.MkdirTemp(os.TempDir(), "yass-ipc-")
		if err != nil {
			log.Fatalf("temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		sockPath = filepath.Join(dir, "yass.sock")

		inst, err := yass.OpenContext(ctx, yass.Options{Mock: true})
		if err != nil {
			log.Fatalf("open mock yass: %v", err)
		}
		defer func() { _ = inst.Close() }()

		gw, err := inst.Gateway(sockPath, "example-local-token")
		if err != nil {
			log.Fatalf("gateway init: %v", err)
		}
		if err := gw.Start(); err != nil {
			log.Fatalf("gateway start: %v", err)
		}
		defer func() { _ = gw.Close(context.Background()) }()
		*token = "example-local-token"
	}

	cli := ipc.Dial(sockPath, *token)
	ver, err := cli.Version(ctx)
	if err != nil {
		log.Fatalf("ipc version: %v", err)
	}
	dev, err := cli.Device(ctx)
	if err != nil {
		log.Fatalf("ipc device: %v", err)
	}
	audioSt, err := cli.AudioState(ctx)
	if err != nil {
		log.Fatalf("ipc audio state: %v", err)
	}
	dispInfo, err := cli.DisplayInfo(ctx)
	if err != nil {
		log.Fatalf("ipc display info: %v", err)
	}
	inputSt, err := cli.InputState(ctx)
	if err != nil {
		log.Fatalf("ipc input state: %v", err)
	}
	hasLED, err := cli.HasFeature(ctx, capability.FeatureLEDRGB)
	if err != nil {
		log.Fatalf("ipc has feature: %v", err)
	}

	report := struct {
		Version   ipc.GatewayInfo   `json:"version"`
		Device    capability.Device `json:"device"`
		HasLEDRGB bool              `json:"has_led_rgb"`
		Audio     hal.AudioState    `json:"audio"`
		Display   hal.DisplayInfo   `json:"display"`
		Input     hal.InputState    `json:"input"`
	}{
		Version:   ver,
		Device:    dev,
		HasLEDRGB: hasLED,
		Audio:     audioSt,
		Display:   dispInfo,
		Input:     inputSt,
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "encode: %v\n", err)
		os.Exit(1)
	}
}
