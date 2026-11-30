package ipc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func (g *Gateway) audioState(w http.ResponseWriter, r *http.Request) {
	ac := g.h.Audio()
	if sc, ok := ac.(hal.AudioStateController); ok {
		writeJSON(w, http.StatusOK, sc.AudioState())
		return
	}
	st := hal.AudioState{
		PlaybackAvailable: ac.PlaybackAvailable(),
		CaptureAvailable:  ac.CaptureAvailable(),
	}
	if mc, ok := ac.(interface{ MuteAvailable() bool }); ok {
		st.MuteAvailable = mc.MuteAvailable()
	} else if _, err := ac.IsMuted(); !errors.Is(err, hal.ErrUnsupported) {
		st.MuteAvailable = true
	}
	if v, err := ac.Volume(); err == nil {
		st.Volume = v
		st.VolumeKnown = true
	}
	if m, err := ac.IsMuted(); err == nil {
		st.Muted = m
		st.MuteKnown = true
	}
	writeJSON(w, http.StatusOK, st)
}

func (g *Gateway) displayInfo(w http.ResponseWriter, r *http.Request) {
	dc := g.h.Display()
	if dic, ok := dc.(hal.DisplayInfoController); ok {
		writeJSON(w, http.StatusOK, dic.DisplayInfo())
		return
	}
	writeJSON(w, http.StatusOK, hal.DisplayInfo{
		Available: dc.IsAvailable(),
		Kind:      "unknown",
	})
}

func (g *Gateway) inputState(w http.ResponseWriter, r *http.Request) {
	ic := g.h.Input()
	var st hal.InputState
	if iic, ok := ic.(hal.InputInfoController); ok {
		st = iic.InputState()
	} else if mc, ok := ic.(hal.MicMuteStateController); ok {
		st.MicMuted, st.MicMuteKnown = mc.MicMuteState()
	} else if ic != nil {
		st.MicMuted = ic.IsMicMuted()
		st.MicMuteKnown = false
	}
	st.ButtonsAvailable = st.ButtonsAvailable || g.caps.Has(capability.FeatureInputBtns)
	st.MicSwitchAvailable = st.MicSwitchAvailable || g.caps.Has(capability.FeatureInputMicSw)
	if st.MicSwitchAvailable {
		st.MicSwitchConfirmedAbsent = false
	}
	writeJSON(w, http.StatusOK, st)
}

// micCaptureAllowed enforces fail-closed microphone privacy:
//   - Any reported hardware/logical mute denies capture immediately.
//   - When a hardware switch capability is declared (or MicMuteStateController
//     is implemented), mute state must be explicitly confirmed as unmuted (known=true).
//   - Absence of FeatureInputMicSw does NOT prove there is no switch/mute;
//     an unknown state still blocks capture unless the input driver explicitly
//     confirms the absence of a hardware switch via MicSwitchConfirmedAbsent.
func (g *Gateway) micCaptureAllowed() (bool, string) {
	ic := g.h.Input()
	if ic == nil {
		return false, "microphone mute state unknown"
	}
	hasSwitchCap := g.caps.Has(capability.FeatureInputMicSw)
	if mc, ok := ic.(hal.MicMuteStateController); ok {
		muted, known := mc.MicMuteState()
		if muted || ic.IsMicMuted() {
			return false, "microphone is hardware muted"
		}
		if known {
			return true, ""
		}
		if !hasSwitchCap {
			if iic, ok := ic.(hal.InputInfoController); ok {
				st := iic.InputState()
				if !st.MicSwitchAvailable && st.MicSwitchConfirmedAbsent {
					return true, ""
				}
			}
		}
		return false, "hardware microphone mute state unknown"
	}
	if ic.IsMicMuted() {
		return false, "microphone is muted"
	}
	if !hasSwitchCap {
		if iic, ok := ic.(hal.InputInfoController); ok {
			st := iic.InputState()
			if st.MicMuteKnown && !st.MicMuted {
				return true, ""
			}
			if !st.MicSwitchAvailable && st.MicSwitchConfirmedAbsent {
				return true, ""
			}
		}
	}
	return false, "hardware microphone mute state unknown"
}

func (g *Gateway) audioCapture(w http.ResponseWriter, r *http.Request) {
	if !g.opts.AllowAudioCapture {
		http.Error(w, "audio capture disabled by configuration", http.StatusForbidden)
		return
	}
	if !g.caps.Has(capability.FeatureAudioCap) {
		http.Error(w, "unsupported", http.StatusNotImplemented)
		return
	}
	if ok, reason := g.micCaptureAllowed(); !ok {
		http.Error(w, reason, http.StatusForbidden)
		return
	}

	q := r.URL.Query()
	var rate, channels int
	if raw := q.Get("rate"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < audio.MinSampleRate || v > audio.MaxSampleRate {
			http.Error(w, "invalid sample rate", http.StatusBadRequest)
			return
		}
		rate = v
	}
	if raw := q.Get("channels"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 16 {
			http.Error(w, "invalid channel count", http.StatusBadRequest)
			return
		}
		channels = v
	}

	g.captureMu.Lock()
	if g.captureActive {
		g.captureMu.Unlock()
		http.Error(w, "capture stream already active", http.StatusConflict)
		return
	}
	g.captureActive = true
	g.captureMu.Unlock()
	defer func() {
		g.captureMu.Lock()
		g.captureActive = false
		g.captureMu.Unlock()
	}()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-g.lifetime.Done():
			cancel()
		case <-ctx.Done():
		}
	}()

	stream, err := g.h.Audio().StartCapture(ctx, rate, channels)
	if err != nil {
		if errors.Is(err, hal.ErrBusy) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if errors.Is(err, hal.ErrUnsupported) {
			http.Error(w, "unsupported", http.StatusNotImplemented)
			return
		}
		http.Error(w, "capture unavailable", http.StatusServiceUnavailable)
		return
	}
	defer stream.Close()

	// Monitor mute transitions, permission revocation, request cancellation, and
	// gateway shutdown regardless of static capability flags so any privacy or
	// authorization change tears down streaming and unblocks stream.Read.
	// Note: detection latency for hardware mute transitions reflects underlying
	// evdev/controller state updates and the monitor poll interval.
	stopMon := make(chan struct{})
	monDone := make(chan struct{})
	go func() {
		defer close(monDone)
		t := time.NewTicker(25 * time.Millisecond)
		defer t.Stop()
		for {
			tokCh := g.tokChangedCh()
			select {
			case <-stopMon:
				return
			case <-ctx.Done():
				_ = stream.Close()
				return
			case <-tokCh:
				if !g.auth(r, PermAudioCapture) {
					cancel()
					_ = stream.Close()
					return
				}
			case <-t.C:
				if !g.auth(r, PermAudioCapture) {
					cancel()
					_ = stream.Close()
					return
				}
				if ok, _ := g.micCaptureAllowed(); !ok {
					cancel()
					_ = stream.Close()
					return
				}
			}
		}
	}()
	defer func() {
		close(stopMon)
		_ = stream.Close()
		<-monDone
	}()

	if !g.auth(r, PermAudioCapture) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if ok, reason := g.micCaptureAllowed(); !ok {
		http.Error(w, reason, http.StatusForbidden)
		return
	}

	if rate <= 0 || channels <= 0 {
		if fc, ok := g.h.Audio().(hal.AudioFormatsController); ok {
			fmts := fc.AudioFormats()
			if rate <= 0 {
				rate = fmts.CaptureRate
			}
			if channels <= 0 {
				channels = fmts.CaptureChannels
			}
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Audio-Format", "S16_LE")
	if rate > 0 {
		w.Header().Set("X-Audio-Rate", strconv.Itoa(rate))
	}
	if channels > 0 {
		w.Header().Set("X-Audio-Channels", strconv.Itoa(channels))
	}
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}
	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil || !g.auth(r, PermAudioCapture) {
			return
		}
		if ok, _ := g.micCaptureAllowed(); !ok {
			return
		}
		n, readErr := stream.Read(buf)
		if n > 0 {
			if ctx.Err() != nil || !g.auth(r, PermAudioCapture) {
				return
			}
			if ok, _ := g.micCaptureAllowed(); !ok {
				return
			}
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if ctx.Err() != nil && !errors.Is(readErr, io.EOF) {
				g.opts.logger().Printf("ipc: capture stopped: %v", fmt.Errorf("%w", readErr))
			}
			return
		}
	}
}
