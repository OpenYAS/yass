// Example: inspect live audio, display geometry, and input state through YASS.
//
// Demonstrates standalone use of YASS optional HAL extensions
// (AudioStateController, DisplayInfoController, InputInfoController) or
// talking to a running yassd gateway over UNIX IPC.
//
// Usage:
//
//	go run ./examples/state-info
//	go run ./examples/state-info -socket /run/yassd.sock -token <token>
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/ipc"
)

func main() {
	log.SetFlags(0)
	model := flag.String("model", "", "force station model (omit for auto-detection)")
	mock := flag.Bool("mock", true, "use the mock device when -socket is empty")
	socket := flag.String("socket", "", "connect to an existing yassd UNIX socket instead of opening HAL")
	token := flag.String("token", "", "optional bearer token for UNIX IPC")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	type snapshot struct {
		Device  any             `json:"device"`
		Audio   hal.AudioState  `json:"audio"`
		Display hal.DisplayInfo `json:"display"`
		Input   hal.InputState  `json:"input"`
	}

	var out snapshot
	if *socket != "" {
		c := ipc.Dial(*socket, *token)
		dev, err := c.Device(ctx)
		if err != nil {
			log.Fatalf("ipc device: %v", err)
		}
		aSt, err := c.AudioState(ctx)
		if err != nil {
			log.Fatalf("ipc audio state: %v", err)
		}
		dInfo, err := c.DisplayInfo(ctx)
		if err != nil {
			log.Fatalf("ipc display info: %v", err)
		}
		iSt, err := c.InputState(ctx)
		if err != nil {
			log.Fatalf("ipc input state: %v", err)
		}
		out = snapshot{Device: dev, Audio: aSt, Display: dInfo, Input: iSt}
	} else {
		inst, err := yass.OpenContext(ctx, yass.Options{Mock: *mock, Model: *model})
		if err != nil {
			log.Fatalf("open device: %v", err)
		}
		defer func() { _ = inst.Close() }()

		caps := inst.Capabilities()
		h := inst.HAL()
		var aSt hal.AudioState
		if sc, ok := h.Audio().(hal.AudioStateController); ok {
			aSt = sc.AudioState()
		}
		var dInfo hal.DisplayInfo
		if dc, ok := h.Display().(hal.DisplayInfoController); ok {
			dInfo = dc.DisplayInfo()
		} else {
			dInfo = hal.DisplayInfo{Available: h.Display().IsAvailable(), Kind: "unknown"}
		}
		var iSt hal.InputState
		if ic, ok := h.Input().(hal.InputInfoController); ok {
			iSt = ic.InputState()
		} else {
			iSt = hal.InputState{MicMuted: h.Input().IsMicMuted(), MicMuteKnown: true}
		}
		out = snapshot{Device: caps, Audio: aSt, Display: dInfo, Input: iSt}
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(os.Stderr, "encode error: %v\n", err)
		os.Exit(1)
	}
}
