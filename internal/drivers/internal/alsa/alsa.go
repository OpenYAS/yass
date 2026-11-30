// Package alsa implements the shared ALSA audio path (amixer/aplay/
// arecord) used by the bundled station drivers. Model differences are
// expressed through Config.
package alsa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenYAS/yass/internal/process"
	"github.com/OpenYAS/yass/pkg/audio"
	"github.com/OpenYAS/yass/pkg/hal"
)

// Config parameterizes the shared ALSA audio driver across models.
type Config struct {
	PlaybackDevice     string                                                                 // aplay -D target, usually "default"
	CaptureDevice      string                                                                 // arecord -D target; empty disables capture
	DefaultRate        int                                                                    // rate assumed when format omits it
	DefaultCh          int                                                                    // channels assumed when format omits them
	DuplicateMono      bool                                                                   // duplicate mono to stereo before playback
	Chime              audio.Chime                                                            // feedback tone rendered by PlayChime
	MuteControl        string                                                                 // amixer simple control for mute; empty = unsupported
	MuteControls       []string                                                               // optional additional amixer mute controls switched together
	MuteInverted       bool                                                                   // active-high mute control (e.g. Station Lite "SPK mute"): [on]=muted, [off]=unmuted
	VolumeMuteFallback bool                                                                   // use confirmed system-wide volume mixer (0%) when hardware mute control is absent/non-functional
	MuteStatePath      string                                                                 // optional persisted JSON path for software-volume mute state across restarts
	SharedOutputMixer  bool                                                                   // hardware-verified shared system speaker mixer topology (e.g. default softvol Master shared with external sinks like bluealsa-aplay)
	VolumeScript       string                                                                 // optional vendor set-volume script (takes precedence)
	VolumeStatePath    string                                                                 // optional path for vendor mixer state
	SoftwareMixer      bool                                                                   // linear signed S16_LE playback gain instead of amixer (or fallback when KernelControlPath lacks controls)
	ProcessFactory     process.Factory                                                        // optional playback command seam (nil uses exec)
	MixerRunner        func(ctx context.Context, name string, args ...string) ([]byte, error) // optional mixer command seam

	// Pure-Go Linux /dev/snd/controlC* ioctl mixer (used when amixer is absent, e.g. Android 9).
	KernelControlPath    string
	KernelVolumeControls []string
	KernelMuteControls   []string
	KernelMuteInverted   bool
	KernelUnmuteControls []KernelControlValue
	KernelMixerFactory   func(path string) (KernelMixer, error)

	// Pure-Go Linux /dev/snd/pcmC*D*c direct ioctl capture (used when arecord is absent).
	DirectCapturePath         string
	DirectCapturePeriodFrames int
	DirectCapturePeriods      int
	DirectCaptureOpener       func(ctx context.Context, cfg DirectPCMConfig) (io.ReadCloser, error)
	DirectAECPath             string

	// Pure-Go Linux /dev/snd/pcmC*D*p direct ioctl playback (used when aplay is absent
	// or PreferDirectPlayback is set). Preserves aplay/dmix by default when present.
	DirectPlaybackPath         string
	DirectPlaybackPeriodFrames int
	DirectPlaybackPeriods      int
	DirectPlaybackOpener       func(ctx context.Context, cfg DirectPCMConfig) (io.WriteCloser, error)
	PreferDirectPlayback       bool

	// CaptureRate/CaptureChannels fix the arecord parameters for devices
	// with a single supported format (0 = honor the caller's request).
	CaptureRate     int
	CaptureChannels int
	// CaptureOutputRate/Channels describe the returned stream, after any
	// transform. Nonzero values fix the public format; incompatible caller
	// requests fail before arecord is launched. Omitted request fields use
	// these values, or fixed capture values, or 16 kHz mono respectively.
	CaptureOutputRate     int
	CaptureOutputChannels int
	// CaptureTransform wraps the raw arecord stream, e.g. to decimate a
	// multi-channel microphone array. It may be nil.
	CaptureTransform func(src io.ReadCloser, cmd *exec.Cmd, cancel context.CancelFunc) io.ReadCloser

	// PreplayUnmute runs `amixer sset <control> <value>` right before
	// playback. Only verified control names should be configured; one
	// observed control does not establish per-amplifier control names.
	PreplayUnmute []UnmuteControl

	// MicGainControl is the amixer simple control for the microphone path
	// gain (e.g. "PDM Gain" on Station Lite). Empty = the model has no
	// microphone gain control and Set/Get return hal.ErrUnsupported.
	MicGainControl string
	// MicGainMin/MicGainMax bound the accepted gain values (e.g. 0..48 on
	// Station Lite). Values outside the range are rejected before any mixer
	// call.
	MicGainMin int
	MicGainMax int
	// VolumeSettleMs pauses after the unmute/volume changes before
	// starting aplay: hardvold-like mixers apply volume asynchronously
	// (~100 ms on Orion).
	VolumeSettleMs int

	// MaxVolumeLimit optionally caps the maximum volume (0..100).
	// A value <= 0 defaults to 100 (uncapped).
	MaxVolumeLimit int

	// Multichannel and AEC capture parameters
	RawCaptureDevice    string
	RawCaptureRate      int
	RawCaptureChannels  int
	RawCaptureTransform func(src io.ReadCloser, cmd *exec.Cmd, cancel context.CancelFunc) io.ReadCloser
	RawStreamInfo       hal.AudioStreamInfo

	AECDevice           string
	AECRate             int
	AECChannels         int
	AECStreamInfo       hal.AudioStreamInfo
	AECProbe            func() bool   // optional probe hook; nil uses hardware/config discovery
	CloseTimeout        time.Duration // max wait for in-flight operations during Close; 0 uses default 3s
	WrapRawAsWAV        bool          // package raw PCM as RIFF/WAVE before feeding aplay
	PostEOFDrainTimeout time.Duration // timeout to bound aplay draining after input EOF; 0 disables
}

// UnmuteControl is one amixer control forced before playback.
type UnmuteControl struct {
	Control string
	Value   string
}

type audioState int

const (
	audioStateOpen audioState = iota
	audioStateClosing
	audioStateClosed
)

// Audio implements hal.AudioController for the standard amixer/aplay/
// arecord path shared by all bundled models. Device-specific behavior is
// selected through Config.
type Audio struct {
	cfg Config
	lg  *log.Logger

	ctx      context.Context
	cancel   context.CancelFunc
	inFlight sync.WaitGroup

	mu                sync.Mutex
	current           *playbackSession
	proc              process.OwnedProcess
	softVolume        int
	muteMu            sync.Mutex // orders hardware/software mute commands, volume-fallback ops, and userMuted
	userMuted         bool
	lastMuteReq       *bool
	lastMuteErr       error
	softMuteActive    bool
	savedMuteVol      int
	savedMuteVolKnown bool
	captures          map[*captureSession]struct{}
	state             audioState
	closeDone         chan struct{}
	closeErr          error

	// micGain serialization: one amixer control must never receive
	// concurrent conflicting sset calls (task 8). The mutex covers the
	// mixer call and the last-known bookkeeping; long playback/capture
	// operations never hold it.
	micGainMu    sync.Mutex
	micGainLast  int
	micGainKnown bool

	kernelMixerMu  sync.Mutex
	kernelMixer    KernelMixer
	kernelMixerBad bool
}

var _ hal.StreamAudioController = (*Audio)(nil)

type captureSession struct {
	closer io.ReadCloser
	cancel context.CancelFunc
}

type trackedCloser struct {
	io.ReadCloser
	onClose func() error
	once    sync.Once
	err     error
}

func (t *trackedCloser) Close() error {
	t.once.Do(func() {
		t.err = t.onClose()
	})
	return t.err
}

type playbackSession struct {
	done   chan struct{}
	cancel context.CancelFunc
}

// New builds an Audio controller with normalized defaults.
func New(cfg Config, lg *log.Logger) *Audio {
	if lg == nil {
		lg = log.Default()
	}
	if cfg.PlaybackDevice == "" {
		cfg.PlaybackDevice = "default"
	}
	if cfg.DefaultRate <= 0 {
		cfg.DefaultRate = audio.ChimeSampleRate
	}
	if cfg.DefaultCh <= 0 {
		cfg.DefaultCh = 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &Audio{
		cfg:        cfg,
		lg:         lg,
		ctx:        ctx,
		cancel:     cancel,
		softVolume: 50,
		proc:       process.OwnedProcess{Factory: cfg.ProcessFactory},
		captures:   make(map[*captureSession]struct{}),
		state:      audioStateOpen,
		closeDone:  make(chan struct{}),
	}
	a.loadMuteState()
	return a
}

func (a *Audio) runMixer(ctx context.Context, name string, args ...string) ([]byte, error) {
	if a.cfg.MixerRunner != nil {
		return a.cfg.MixerRunner(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (a *Audio) isClosed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state != audioStateOpen
}

func (a *Audio) muteControls() []string {
	if a.cfg.MuteControl == "" && len(a.cfg.MuteControls) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, 1+len(a.cfg.MuteControls))
	out := make([]string, 0, 1+len(a.cfg.MuteControls))
	for _, c := range append([]string{a.cfg.MuteControl}, a.cfg.MuteControls...) {
		if c == "" {
			continue
		}
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	return out
}

func (a *Audio) resolveKernelMixer() KernelMixer {
	if a.cfg.KernelControlPath == "" && a.cfg.KernelMixerFactory == nil {
		return nil
	}
	a.kernelMixerMu.Lock()
	defer a.kernelMixerMu.Unlock()
	if a.isClosed() || a.kernelMixerBad {
		return nil
	}
	if a.kernelMixer != nil {
		return a.kernelMixer
	}
	var (
		km  KernelMixer
		err error
	)
	if a.cfg.KernelMixerFactory != nil {
		km, err = a.cfg.KernelMixerFactory(a.cfg.KernelControlPath)
	} else {
		km, err = openKernelMixer(a.cfg.KernelControlPath)
	}
	if err != nil || km == nil {
		a.kernelMixerBad = true
		return nil
	}
	req := ""
	if len(a.cfg.KernelVolumeControls) > 0 {
		req = a.cfg.KernelVolumeControls[0]
	} else if len(a.cfg.KernelMuteControls) > 0 {
		req = a.cfg.KernelMuteControls[0]
	}
	if req != "" && !km.HasControl(req) {
		_ = km.Close()
		a.kernelMixerBad = true
		return nil
	}
	a.kernelMixer = km
	return km
}

func (a *Audio) useKernelVolume() (KernelMixer, bool) {
	if len(a.cfg.KernelVolumeControls) == 0 {
		return nil, false
	}
	km := a.resolveKernelMixer()
	if km == nil || !km.HasControl(a.cfg.KernelVolumeControls[0]) {
		return nil, false
	}
	return km, true
}

func (a *Audio) useKernelMute() (KernelMixer, bool) {
	if len(a.cfg.KernelMuteControls) == 0 {
		return nil, false
	}
	km := a.resolveKernelMixer()
	if km == nil || !km.HasControl(a.cfg.KernelMuteControls[0]) {
		return nil, false
	}
	return km, true
}

func (a *Audio) useKernelMicGain() (KernelMixer, bool) {
	if a.cfg.MicGainControl == "" {
		return nil, false
	}
	km := a.resolveKernelMixer()
	if km == nil || !km.HasControl(a.cfg.MicGainControl) {
		return nil, false
	}
	return km, true
}

func (a *Audio) shouldSoftwareScale() bool {
	if !a.cfg.SoftwareMixer {
		return false
	}
	_, hwVol := a.useKernelVolume()
	return !hwVol
}

type persistedMuteState struct {
	Muted       bool `json:"muted"`
	SavedVolume int  `json:"saved_volume"`
	Known       bool `json:"known"`
}

func (a *Audio) loadMuteState() {
	if a.cfg.MuteStatePath == "" {
		return
	}
	data, err := os.ReadFile(a.cfg.MuteStatePath)
	if err != nil {
		return
	}
	var ps persistedMuteState
	if json.Unmarshal(data, &ps) != nil {
		return
	}
	a.softMuteActive = ps.Muted
	a.savedMuteVol = ps.SavedVolume
	a.savedMuteVolKnown = ps.Known
	a.userMuted = ps.Muted
}

func (a *Audio) persistMuteState(muted bool, savedVol int, known bool) {
	if a.cfg.MuteStatePath == "" {
		return
	}
	payload, err := json.Marshal(persistedMuteState{
		Muted:       muted,
		SavedVolume: savedVol,
		Known:       known,
	})
	if err != nil {
		return
	}
	dir := filepath.Dir(a.cfg.MuteStatePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return
	}
	_ = writeFileAtomic(a.cfg.MuteStatePath, ".speaker-mute-*", payload, 0644)
}

func writeFileAtomic(path, pattern string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func copyBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

func (a *Audio) clampVolume(volume int) int {
	if volume < 0 {
		volume = 0
	} else if volume > 100 {
		volume = 100
	}
	if a.cfg.MaxVolumeLimit > 0 && volume > a.cfg.MaxVolumeLimit {
		volume = a.cfg.MaxVolumeLimit
	}
	return volume
}

func (a *Audio) readRawSystemVolume(ctx context.Context) (int, error) {
	if km, ok := a.useKernelVolume(); ok {
		v, err := km.GetVolumePercent(a.cfg.KernelVolumeControls)
		if err != nil && a.isClosed() {
			return 0, hal.ErrUnavailable
		}
		return v, err
	}
	out, err := a.runMixer(ctx, "amixer", "get", "Master")
	if err != nil {
		if a.isClosed() {
			return 0, hal.ErrUnavailable
		}
		return 0, fmt.Errorf("amixer volume unavailable")
	}
	return parseAmixerPercent(string(out))
}

func (a *Audio) writeRawSystemVolume(ctx context.Context, volume int) error {
	if km, ok := a.useKernelVolume(); ok {
		if err := km.SetVolumePercent(a.cfg.KernelVolumeControls, volume); err != nil {
			if a.isClosed() {
				return hal.ErrUnavailable
			}
			return err
		}
		return nil
	}
	if a.cfg.VolumeScript != "" {
		if _, statErr := os.Stat(a.cfg.VolumeScript); statErr == nil {
			_, runErr := a.runMixer(ctx, a.cfg.VolumeScript, strconv.Itoa(volume))
			if runErr == nil {
				return nil
			}
			if a.isClosed() {
				return hal.ErrUnavailable
			}
		}
	}
	if _, err := a.runMixer(ctx, "amixer", "set", "Master", fmt.Sprintf("%d%%", volume)); err != nil {
		if a.isClosed() {
			return hal.ErrUnavailable
		}
		return err
	}
	return nil
}

// Volume returns the current mixer volume (0..100).
// When software-volume mute fallback is active and hardware remains at 0%,
// it returns the saved user target volume instead of leaking 0%.
func (a *Audio) Volume() (int, error) {
	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return 0, hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	if a.shouldSoftwareScale() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.state != audioStateOpen {
			return 0, hal.ErrUnavailable
		}
		return a.softVolume, nil
	}

	opCtx, opCancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer opCancel()

	a.muteMu.Lock()
	defer a.muteMu.Unlock()

	hwVol, err := a.readRawSystemVolume(opCtx)
	if err != nil {
		return 0, err
	}
	if a.hasSystemVolumeMuteFallback() && a.softMuteActive {
		if hwVol == 0 {
			if a.savedMuteVolKnown {
				return a.clampVolume(a.savedMuteVol), nil
			}
			return 0, nil
		}
		// External tool unmuted Master; reconcile instead of reporting stale mute.
		a.softMuteActive = false
		a.userMuted = false
		a.lastMuteErr = nil
		a.persistMuteState(false, hwVol, true)
	}
	return hwVol, nil
}

// parseAmixerPercent extracts the first "[NN%]" from amixer output.
func parseAmixerPercent(s string) (int, error) {
	idx := strings.Index(s, "[")
	if idx != -1 {
		end := strings.Index(s[idx:], "%")
		if end != -1 {
			if v, err := strconv.Atoi(s[idx+1 : idx+end]); err == nil {
				return v, nil
			}
		}
	}
	return 0, fmt.Errorf("amixer volume unavailable")
}

// SetVolume sets the mixer volume; the value is clamped to 0..100
// (and to MaxVolumeLimit if configured). If software-volume mute fallback is
// currently holding hardware at 0%, SetVolume preserves the mute and updates
// the saved target volume to restore on unmute.
func (a *Audio) SetVolume(volume int) error {
	volume = a.clampVolume(volume)

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	if a.shouldSoftwareScale() {
		a.mu.Lock()
		if a.state != audioStateOpen {
			a.mu.Unlock()
			return hal.ErrUnavailable
		}
		a.softVolume = volume
		a.mu.Unlock()
		a.lg.Printf("[alsa] software volume set to %d%%", volume)
		return nil
	}

	opCtx, opCancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer opCancel()

	a.muteMu.Lock()
	defer a.muteMu.Unlock()

	if a.hasSystemVolumeMuteFallback() && a.softMuteActive {
		hwVol, err := a.readRawSystemVolume(opCtx)
		if err != nil {
			return err
		}
		if hwVol == 0 {
			a.savedMuteVol = volume
			a.savedMuteVolKnown = true
			a.persistMuteState(true, volume, true)
			a.saveVendorVolume(volume)
			return nil
		}
		a.softMuteActive = false
		a.userMuted = false
		a.lastMuteErr = nil
	}

	if err := a.writeRawSystemVolume(opCtx, volume); err != nil {
		return err
	}
	a.persistMuteState(false, volume, true)
	a.saveVendorVolume(volume)
	return nil
}

// saveVendorVolume persists the volume for coexisting vendor tooling;
// failures are ignored by design.
func (a *Audio) saveVendorVolume(volume int) {
	if a.cfg.VolumeStatePath == "" {
		return
	}
	_ = writeFileAtomic(a.cfg.VolumeStatePath, ".volume-state-*", []byte(strconv.Itoa(volume)), 0644)
}

func (a *Audio) hasHardwareMute() bool {
	if len(a.muteControls()) > 0 {
		return true
	}
	_, ok := a.useKernelMute()
	return ok
}

func (a *Audio) hasSystemVolumeMuteFallback() bool {
	return a.cfg.VolumeMuteFallback && !a.hasHardwareMute() && !a.shouldSoftwareScale()
}

// HardwareMuteAvailable reports whether a hardware mute control is configured and present.
func (a *Audio) HardwareMuteAvailable() bool {
	return a.hasHardwareMute()
}

// MuteAvailable reports whether speaker mute is supported (either by hardware
// mute controls or an explicitly enabled system-wide volume fallback).
func (a *Audio) MuteAvailable() bool {
	return a.hasHardwareMute() || a.hasSystemVolumeMuteFallback()
}

func parseAmixerMuteState(out string, inverted bool) (bool, error) {
	hasOn := strings.Contains(out, "[on]")
	hasOff := strings.Contains(out, "[off]")
	if !hasOn && !hasOff {
		return false, fmt.Errorf("%w: amixer mute state missing [on]/[off]", hal.ErrMuteUnverified)
	}
	if hasOn && hasOff {
		return false, fmt.Errorf("%w: mixed [on]/[off] states in control output", hal.ErrMutePartial)
	}
	if inverted {
		return hasOn, nil
	}
	return hasOff, nil
}

func (a *Audio) readAmixerMuteLocked(ctx context.Context, ctrls []string) (bool, error) {
	mutedCount, unmutedCount := 0, 0
	for _, c := range ctrls {
		out, err := a.runMixer(ctx, "amixer", "get", c)
		if err != nil {
			if a.isClosed() {
				return false, hal.ErrUnavailable
			}
			return false, err
		}
		m, err := parseAmixerMuteState(string(out), a.cfg.MuteInverted)
		if err != nil {
			return false, fmt.Errorf("control %q: %w", c, err)
		}
		if m {
			mutedCount++
		} else {
			unmutedCount++
		}
	}
	if mutedCount > 0 && unmutedCount > 0 {
		return false, fmt.Errorf("%w: %d of %d controls muted", hal.ErrMutePartial, mutedCount, len(ctrls))
	}
	return mutedCount == len(ctrls), nil
}

func (a *Audio) readKernelMuteLocked(km KernelMixer) (bool, error) {
	ctrls := a.cfg.KernelMuteControls
	mutedCount, unmutedCount := 0, 0
	for _, c := range ctrls {
		m, err := km.GetMuted([]string{c}, a.cfg.KernelMuteInverted)
		if err != nil {
			if a.isClosed() {
				return false, hal.ErrUnavailable
			}
			return false, fmt.Errorf("control %q: %w", c, err)
		}
		if m {
			mutedCount++
		} else {
			unmutedCount++
		}
	}
	if mutedCount > 0 && unmutedCount > 0 {
		return false, fmt.Errorf("%w: %d of %d controls muted", hal.ErrMutePartial, mutedCount, len(ctrls))
	}
	return mutedCount == len(ctrls), nil
}

func (a *Audio) readMutedLocked(ctx context.Context) (bool, error) {
	if ctrls := a.muteControls(); len(ctrls) > 0 {
		return a.readAmixerMuteLocked(ctx, ctrls)
	}
	if km, ok := a.useKernelMute(); ok {
		return a.readKernelMuteLocked(km)
	}
	if a.hasSystemVolumeMuteFallback() {
		if !a.softMuteActive {
			return false, nil
		}
		hwVol, err := a.readRawSystemVolume(ctx)
		if err != nil {
			return false, err
		}
		if hwVol == 0 {
			return true, nil
		}
		a.softMuteActive = false
		a.userMuted = false
		a.lastMuteErr = nil
		a.persistMuteState(false, hwVol, true)
		return false, nil
	}
	return false, hal.ErrUnsupported
}

// IsMuted reports the verified mute state, or hal.ErrUnsupported when
// neither hardware mute nor system-wide volume mute fallback is enabled.
func (a *Audio) IsMuted() (bool, error) {
	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return false, hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	opCtx, opCancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer opCancel()

	a.muteMu.Lock()
	defer a.muteMu.Unlock()
	return a.readMutedLocked(opCtx)
}

func (a *Audio) muteAction(muted bool) string {
	if a.cfg.MuteInverted {
		if muted {
			return "on"
		}
		return "off"
	}
	if muted {
		return "mute"
	}
	return "unmute"
}

// SetMuted sets and verifies the hardware mute (or explicit system-wide
// software volume fallback), or returns hal.ErrUnsupported / hal.ErrMuteUnverified.
func (a *Audio) SetMuted(muted bool) error {
	ctrls := a.muteControls()
	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	opCtx, opCancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer opCancel()

	a.muteMu.Lock()
	defer a.muteMu.Unlock()

	req := muted
	a.lastMuteReq = &req

	if len(ctrls) > 0 {
		if err := opCtx.Err(); err != nil {
			if a.isClosed() {
				a.lastMuteErr = hal.ErrUnavailable
				return hal.ErrUnavailable
			}
			a.lastMuteErr = err
			return err
		}
		val := a.muteAction(muted)
		var errs []error
		for _, c := range ctrls {
			if _, err := a.runMixer(opCtx, "amixer", "sset", c, val); err != nil {
				if a.isClosed() {
					a.lastMuteErr = hal.ErrUnavailable
					return hal.ErrUnavailable
				}
				errs = append(errs, fmt.Errorf("control %q: %w", c, err))
			}
		}
		if len(errs) > 0 {
			err := errors.Join(errs...)
			a.lastMuteErr = err
			return err
		}
		actual, verErr := a.readAmixerMuteLocked(opCtx, ctrls)
		if verErr != nil {
			if errors.Is(verErr, hal.ErrUnavailable) {
				a.lastMuteErr = hal.ErrUnavailable
				return hal.ErrUnavailable
			}
			err := fmt.Errorf("%w: %w", hal.ErrMuteUnverified, verErr)
			a.lastMuteErr = err
			return err
		}
		a.userMuted = actual
		if actual != muted {
			err := fmt.Errorf("%w: requested muted=%v, hardware readback=%v", hal.ErrMuteUnverified, muted, actual)
			a.lastMuteErr = err
			return err
		}
		a.lastMuteErr = nil
		return nil
	}

	if km, ok := a.useKernelMute(); ok {
		var errs []error
		if !muted {
			for _, u := range a.cfg.KernelUnmuteControls {
				if !km.HasControl(u.Control) {
					continue
				}
				if err := km.SetInt(u.Control, u.Value); err != nil {
					if a.isClosed() {
						a.lastMuteErr = hal.ErrUnavailable
						return hal.ErrUnavailable
					}
					errs = append(errs, fmt.Errorf("control %q: %w", u.Control, err))
				}
			}
		}
		if err := km.SetMuted(a.cfg.KernelMuteControls, a.cfg.KernelMuteInverted, muted); err != nil {
			if a.isClosed() {
				a.lastMuteErr = hal.ErrUnavailable
				return hal.ErrUnavailable
			}
			errs = append(errs, err)
		}
		if len(errs) > 0 {
			err := errors.Join(errs...)
			a.lastMuteErr = err
			return err
		}
		actual, verErr := a.readKernelMuteLocked(km)
		if verErr != nil {
			if errors.Is(verErr, hal.ErrUnavailable) {
				a.lastMuteErr = hal.ErrUnavailable
				return hal.ErrUnavailable
			}
			err := fmt.Errorf("%w: %w", hal.ErrMuteUnverified, verErr)
			a.lastMuteErr = err
			return err
		}
		a.userMuted = actual
		if actual != muted {
			err := fmt.Errorf("%w: requested muted=%v, kernel readback=%v", hal.ErrMuteUnverified, muted, actual)
			a.lastMuteErr = err
			return err
		}
		a.lastMuteErr = nil
		return nil
	}

	if a.hasSystemVolumeMuteFallback() {
		return a.setSoftwareVolumeMuteLocked(opCtx, muted)
	}

	a.lastMuteErr = hal.ErrUnsupported
	return hal.ErrUnsupported
}

func (a *Audio) setSoftwareVolumeMuteLocked(ctx context.Context, muted bool) error {
	hwVol, err := a.readRawSystemVolume(ctx)
	if err != nil {
		a.lastMuteErr = err
		return err
	}
	if muted {
		if !a.softMuteActive || hwVol > 0 {
			a.savedMuteVol = hwVol
			a.savedMuteVolKnown = true
		}
		if err := a.writeRawSystemVolume(ctx, 0); err != nil {
			a.lastMuteErr = err
			return err
		}
		after, err := a.readRawSystemVolume(ctx)
		if err != nil {
			if errors.Is(err, hal.ErrUnavailable) {
				a.lastMuteErr = hal.ErrUnavailable
				return hal.ErrUnavailable
			}
			verErr := fmt.Errorf("%w: software mute readback failed: %w", hal.ErrMuteUnverified, err)
			a.lastMuteErr = verErr
			return verErr
		}
		if after != 0 {
			verErr := fmt.Errorf("%w: software mute wrote 0%%, hardware readback=%d%%", hal.ErrMuteUnverified, after)
			a.lastMuteErr = verErr
			return verErr
		}
		a.softMuteActive = true
		a.userMuted = true
		a.lastMuteErr = nil
		a.persistMuteState(true, a.savedMuteVol, a.savedMuteVolKnown)
		return nil
	}

	// Unmute via software-volume fallback:
	if !a.softMuteActive {
		a.userMuted = false
		a.lastMuteErr = nil
		return nil
	}
	if hwVol > 0 {
		a.softMuteActive = false
		a.userMuted = false
		a.lastMuteErr = nil
		a.persistMuteState(false, hwVol, true)
		return nil
	}
	if !a.savedMuteVolKnown {
		verErr := fmt.Errorf("%w: previous volume before software mute is unknown", hal.ErrMuteUnverified)
		a.lastMuteErr = verErr
		return verErr
	}
	restore := a.clampVolume(a.savedMuteVol)
	if err := a.writeRawSystemVolume(ctx, restore); err != nil {
		a.lastMuteErr = err
		return err
	}
	after, err := a.readRawSystemVolume(ctx)
	if err != nil {
		if errors.Is(err, hal.ErrUnavailable) {
			a.lastMuteErr = hal.ErrUnavailable
			return hal.ErrUnavailable
		}
		verErr := fmt.Errorf("%w: software unmute readback failed: %w", hal.ErrMuteUnverified, err)
		a.lastMuteErr = verErr
		return verErr
	}
	if after != restore {
		verErr := fmt.Errorf("%w: requested restore volume=%d%%, hardware readback=%d%%", hal.ErrMuteUnverified, restore, after)
		a.lastMuteErr = verErr
		return verErr
	}
	a.softMuteActive = false
	a.userMuted = false
	a.lastMuteErr = nil
	a.persistMuteState(false, restore, true)
	a.saveVendorVolume(restore)
	return nil
}

// MuteStatus returns the detailed requested vs verified speaker mute state.
func (a *Audio) MuteStatus() hal.MuteState {
	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		a.muteMu.Lock()
		req := copyBoolPtr(a.lastMuteReq)
		a.muteMu.Unlock()
		return hal.MuteState{
			Requested: req,
			Mode:      hal.MuteModeUnavailable,
			Error:     hal.ErrUnavailable.Error(),
		}
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	opCtx, opCancel := context.WithTimeout(a.ctx, 2*time.Second)
	defer opCancel()

	a.muteMu.Lock()
	defer a.muteMu.Unlock()

	req := copyBoolPtr(a.lastMuteReq)
	lastErr := a.lastMuteErr
	hwAvail := a.hasHardwareMute()
	swAvail := a.hasSystemVolumeMuteFallback()
	if !hwAvail && !swAvail {
		return hal.MuteState{
			Requested: req,
			Mode:      hal.MuteModeUnsupported,
			Error:     hal.ErrUnsupported.Error(),
		}
	}

	muted, err := a.readMutedLocked(opCtx)
	if err != nil {
		mode := hal.MuteModeUnknown
		switch {
		case errors.Is(err, hal.ErrUnavailable):
			mode = hal.MuteModeUnavailable
		case errors.Is(err, hal.ErrMutePartial):
			mode = hal.MuteModePartial
		}
		return hal.MuteState{
			Requested: req,
			Known:     false,
			Mode:      mode,
			Error:     err.Error(),
		}
	}
	st := hal.MuteState{
		Requested: req,
		Muted:     muted,
		Known:     true,
		Hardware:  hwAvail,
		Software:  !hwAvail && muted,
		Mode:      hal.MuteModeHardware,
	}
	if !hwAvail {
		st.Mode = hal.MuteModeSoftwareVolume
	}
	if lastErr != nil {
		st.Error = lastErr.Error()
	} else if req != nil && *req != muted {
		st.Error = fmt.Sprintf("requested muted=%v, actual=%v", *req, muted)
	}
	return st
}

// SetMicrophoneGain applies the hardware microphone gain
// (cfg.MicGainControl, e.g. "PDM Gain" on Station Lite).
//
// Contracts:
//   - no control configured → hal.ErrUnsupported;
//   - gain outside [MicGainMin, MicGainMax] → error, no mixer call;
//   - ctx cancellation terminates the mixer command;
//   - operations are serialized by micGainMu: one amixer control never
//     receives concurrent conflicting sset calls;
//   - the last applied value is remembered and reported by
//     GetMicrophoneGain; the driver never invents a value it has not set.
func (a *Audio) SetMicrophoneGain(ctx context.Context, gain int) error {
	if a.cfg.MicGainControl == "" {
		return hal.ErrUnsupported
	}
	if gain < a.cfg.MicGainMin || gain > a.cfg.MicGainMax {
		return fmt.Errorf("microphone gain %d out of range [%d..%d]",
			gain, a.cfg.MicGainMin, a.cfg.MicGainMax)
	}

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	// Serialize mixer operations on the same control.
	a.micGainMu.Lock()
	defer a.micGainMu.Unlock()

	if km, ok := a.useKernelMicGain(); ok {
		if err := km.SetInt(a.cfg.MicGainControl, int64(gain)); err != nil {
			if a.isClosed() || errors.Is(err, hal.ErrUnavailable) {
				return hal.ErrUnavailable
			}
			return fmt.Errorf("set microphone gain: %w", err)
		}
		a.micGainLast = gain
		a.micGainKnown = true
		return nil
	}

	opCtx, opCancel := context.WithTimeout(ctx, 2*time.Second)
	defer opCancel()

	if _, err := a.runMixer(opCtx, "amixer", "sset", a.cfg.MicGainControl, strconv.Itoa(gain)); err != nil {
		if a.isClosed() {
			return hal.ErrUnavailable
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("set microphone gain: %w", err)
	}

	// Still under micGainMu: publish the last-known value before releasing.
	a.micGainLast = gain
	a.micGainKnown = true
	return nil
}

// GetMicrophoneGain returns the current hardware microphone gain when live
// readback is supported, or otherwise the last gain applied in this session.
func (a *Audio) GetMicrophoneGain(ctx context.Context) (int, error) {
	st, err := a.MicrophoneGainState(ctx)
	if err != nil {
		return 0, err
	}
	return st.Gain, nil
}

// MicrophoneGainState returns the current microphone gain along with its
// observation source (hardware readback, session-cached write, or unknown).
func (a *Audio) MicrophoneGainState(ctx context.Context) (hal.MicGainStatus, error) {
	if a.cfg.MicGainControl == "" {
		return hal.MicGainStatus{Supported: false, Source: hal.MicGainUnknown}, hal.ErrUnsupported
	}
	lo, hi := a.cfg.MicGainMin, a.cfg.MicGainMax
	a.mu.Lock()
	open := a.state == audioStateOpen
	a.mu.Unlock()
	if !open {
		return hal.MicGainStatus{Min: lo, Max: hi, Supported: true, Available: false, Source: hal.MicGainUnknown}, hal.ErrUnavailable
	}

	a.micGainMu.Lock()
	defer a.micGainMu.Unlock()

	// 1. Live readback from ALSA KernelMixer (when available).
	if km, ok := a.useKernelMicGain(); ok {
		if raw, err := km.GetInt(a.cfg.MicGainControl); err == nil && int(raw) >= lo && int(raw) <= hi {
			return hal.MicGainStatus{
				Min: lo, Max: hi, Gain: int(raw),
				Source: hal.MicGainHardware, Supported: true, Available: true,
			}, nil
		}
	}

	// 2. Live readback from `amixer sget` when output parses unambiguously within [min..max].
	opCtx, opCancel := context.WithTimeout(ctx, time.Second)
	out, err := a.runMixer(opCtx, "amixer", "sget", a.cfg.MicGainControl)
	opCancel()
	if err == nil {
		if hwGain, ok := parseAmixerIntValue(out, lo, hi); ok {
			return hal.MicGainStatus{
				Min: lo, Max: hi, Gain: hwGain,
				Source: hal.MicGainHardware, Supported: true, Available: true,
			}, nil
		}
	}

	// 3. Cached local session write when hardware readback is unavailable/unparseable.
	if a.micGainKnown {
		return hal.MicGainStatus{
			Min: lo, Max: hi, Gain: a.micGainLast,
			Source: hal.MicGainCached, Supported: true, Available: true,
		}, nil
	}

	return hal.MicGainStatus{
		Min: lo, Max: hi, Source: hal.MicGainUnknown, Supported: true, Available: true,
	}, errors.New("microphone gain not observed from hardware or session write")
}

func parseAmixerIntValue(out []byte, minVal, maxVal int) (int, bool) {
	lines := strings.Split(string(out), "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		// cget format: `: values=24` or `: values=24,24`
		if idx := strings.Index(trimmed, "values="); idx >= 0 {
			rest := trimmed[idx+len("values="):]
			if comma := strings.IndexByte(rest, ','); comma >= 0 {
				rest = rest[:comma]
			}
			if v, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && v >= minVal && v <= maxVal {
				return v, true
			}
		}
		// sget simple control format: `Mono: 24 [50%]` or `Front Left: Capture 24 [50%]`
		if strings.HasPrefix(trimmed, "Mono:") || strings.HasPrefix(trimmed, "Front Left:") {
			for _, tok := range strings.Fields(trimmed) {
				tok = strings.TrimRight(tok, ",")
				if v, err := strconv.Atoi(tok); err == nil && v >= minVal && v <= maxVal {
					return v, true
				}
			}
		}
	}
	return 0, false
}

// MicrophoneGainRange reports the supported gain bounds for this model.
func (a *Audio) MicrophoneGainRange() (int, int) {
	return a.cfg.MicGainMin, a.cfg.MicGainMax
}

// Compile-time check: the ALSA driver implements the optional capability
// whenever a control is configured; without one Set returns ErrUnsupported.
var _ hal.MicrophoneGainController = (*Audio)(nil)
var _ hal.MicrophoneGainStatusController = (*Audio)(nil)

// CaptureAvailable reports whether microphone capture can run here.
func (a *Audio) CaptureAvailable() bool {
	if a.cfg.DirectCapturePath != "" {
		if a.cfg.DirectCaptureOpener != nil {
			return true
		}
		if _, err := os.Stat(a.cfg.DirectCapturePath); err == nil {
			return true
		}
	}
	if a.cfg.CaptureDevice == "" {
		return false
	}
	_, err := exec.LookPath("arecord")
	return err == nil
}

// PlaybackAvailable reports whether playback can run here.
func (a *Audio) PlaybackAvailable() bool {
	if a.cfg.DirectPlaybackOpener != nil {
		return true
	}
	if _, err := exec.LookPath("aplay"); err == nil {
		return true
	}
	if a.cfg.DirectPlaybackPath != "" {
		_, err := os.Stat(a.cfg.DirectPlaybackPath)
		return err == nil
	}
	return false
}

func (a *Audio) directPlaybackOpener() (func(context.Context, DirectPCMConfig) (io.WriteCloser, error), bool) {
	if a.cfg.DirectPlaybackOpener != nil {
		return a.cfg.DirectPlaybackOpener, true
	}
	if a.cfg.DirectPlaybackPath == "" {
		return nil, false
	}
	if !a.cfg.PreferDirectPlayback && a.cfg.PlaybackDevice != "" {
		if _, err := exec.LookPath("aplay"); err == nil {
			return nil, false
		}
	}
	return openKernelPlayback, true
}

// captureFormat validates the public request and returns capture input
// parameters. A transform must explicitly declare its actual output format.
func (a *Audio) captureFormat(rate, channels int) (int, int, error) {
	cfg := a.cfg
	if cfg.CaptureTransform != nil && (cfg.CaptureOutputRate <= 0 || cfg.CaptureOutputChannels <= 0) {
		return 0, 0, fmt.Errorf("capture transform output format is not configured")
	}
	outRate, outCh := cfg.CaptureOutputRate, cfg.CaptureOutputChannels
	if outRate == 0 {
		outRate = cfg.CaptureRate
	}
	if outCh == 0 {
		outCh = cfg.CaptureChannels
	}
	if (outRate != 0 && (outRate < audio.MinSampleRate || outRate > audio.MaxSampleRate)) || outCh < 0 || outCh > 1024 {
		return 0, 0, fmt.Errorf("invalid configured capture output format")
	}
	if rate < 0 || channels < 0 {
		return 0, 0, fmt.Errorf("invalid capture format")
	}
	if (rate != 0 && outRate != 0 && rate != outRate) || (channels != 0 && outCh != 0 && channels != outCh) {
		return 0, 0, fmt.Errorf("incompatible capture request %d Hz/%d channels; output is %d Hz/%d channels", rate, channels, outRate, outCh)
	}
	if rate == 0 {
		rate = outRate
		if rate == 0 {
			rate = 16000
		}
	}
	if channels == 0 {
		channels = outCh
		if channels == 0 {
			channels = 1
		}
	}
	if cfg.CaptureTransform == nil && ((cfg.CaptureRate > 0 && rate != cfg.CaptureRate) || (cfg.CaptureChannels > 0 && channels != cfg.CaptureChannels)) {
		return 0, 0, fmt.Errorf("capture output format differs from untransformed input")
	}
	if cfg.CaptureRate > 0 {
		rate = cfg.CaptureRate
	}
	if cfg.CaptureChannels > 0 {
		channels = cfg.CaptureChannels
	}
	if rate < audio.MinSampleRate || rate > audio.MaxSampleRate || channels < 1 || channels > 1024 {
		return 0, 0, fmt.Errorf("invalid capture input format")
	}
	return rate, channels, nil
}

func (a *Audio) startCaptureInternal(ctx context.Context, dev string, sampleRate, channels int, transform func(io.ReadCloser, *exec.Cmd, context.CancelFunc) io.ReadCloser) (io.ReadCloser, error) {
	if dev == "" {
		return nil, hal.ErrUnsupported
	}
	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return nil, hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	captureCtx, cancel := context.WithCancel(ctx)
	var (
		closer io.ReadCloser
		cmd    *exec.Cmd
	)
	if dev == a.cfg.DirectCapturePath || dev == a.cfg.DirectAECPath {
		opener := openKernelPCM
		if a.cfg.DirectCaptureOpener != nil {
			opener = a.cfg.DirectCaptureOpener
		}
		raw, err := opener(captureCtx, DirectPCMConfig{
			Path:         dev,
			Rate:         sampleRate,
			Channels:     channels,
			PeriodFrames: a.cfg.DirectCapturePeriodFrames,
			Periods:      a.cfg.DirectCapturePeriods,
		})
		if err != nil {
			cancel()
			return nil, err
		}
		closer = raw
	} else {
		cmd = exec.CommandContext(captureCtx, "arecord",
			"-D", dev,
			"-t", "raw",
			"-f", "S16_LE",
			"-r", strconv.Itoa(sampleRate),
			"-c", strconv.Itoa(channels),
			"-q",
		)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			cancel()
			return nil, fmt.Errorf("arecord stdout pipe: %w", err)
		}
		if err := cmd.Start(); err != nil {
			cancel()
			_ = stdout.Close()
			return nil, fmt.Errorf("arecord start: %w", err)
		}
		closer = &process.PipeCloser{Cmd: cmd, Pipe: stdout, Cancel: cancel, Stderr: &stderr}
	}

	if transform != nil {
		closer = transform(closer, cmd, cancel)
	}

	sess := &captureSession{cancel: cancel}
	wrapped := &trackedCloser{
		ReadCloser: closer,
		onClose: func() error {
			a.mu.Lock()
			delete(a.captures, sess)
			a.mu.Unlock()
			cancel()
			return closer.Close()
		},
	}
	sess.closer = wrapped

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		_ = wrapped.Close()
		return nil, hal.ErrUnavailable
	}
	a.captures[sess] = struct{}{}
	a.mu.Unlock()

	go func() {
		<-captureCtx.Done()
		_ = wrapped.Close()
	}()
	return wrapped, nil
}

// StartCapture starts capture and returns its S16_LE PCM stream.
// A zero request field uses the configured actual output format; no resampling
// or remixing is performed except by the explicitly configured transform.
// The active capture session is tracked and terminated when Audio.Close is called.
func (a *Audio) StartCapture(ctx context.Context, sampleRate, channels int) (io.ReadCloser, error) {
	dev := a.cfg.DirectCapturePath
	if dev == "" {
		dev = a.cfg.CaptureDevice
	}
	if dev == "" {
		return nil, hal.ErrUnsupported
	}
	var err error
	sampleRate, channels, err = a.captureFormat(sampleRate, channels)
	if err != nil {
		return nil, err
	}
	return a.startCaptureInternal(ctx, dev, sampleRate, channels, a.cfg.CaptureTransform)
}

// NativeStreamInfo reports the primary multichannel hardware capture format.
func (a *Audio) NativeStreamInfo() hal.AudioStreamInfo {
	if a.cfg.RawStreamInfo.Channels > 0 {
		return a.cfg.RawStreamInfo
	}
	rate := a.cfg.CaptureRate
	if rate == 0 {
		rate = 16000
	}
	ch := a.cfg.CaptureChannels
	if ch == 0 {
		ch = 1
	}
	layout := hal.LayoutMono
	if ch == 2 {
		layout = hal.LayoutStereo
	} else if ch == 4 {
		layout = hal.LayoutMics4Ch
	} else if ch == 7 {
		layout = hal.LayoutMics7Ch
	} else if ch > 4 {
		layout = hal.LayoutRaw8Ch
	}
	return hal.AudioStreamInfo{
		SampleRate: rate,
		Channels:   ch,
		Format:     "S16_LE",
		Layout:     layout,
	}
}

// StartRawCapture starts capturing the multichannel audio stream from hardware
// without downmixing to mono.
func (a *Audio) StartRawCapture(ctx context.Context) (io.ReadCloser, hal.AudioStreamInfo, error) {
	dev := a.cfg.RawCaptureDevice
	if dev == "" {
		dev = a.cfg.DirectCapturePath
	}
	if dev == "" {
		dev = a.cfg.CaptureDevice
	}
	if dev == "" {
		return nil, hal.AudioStreamInfo{}, hal.ErrUnsupported
	}
	info := a.NativeStreamInfo()
	rate := a.cfg.RawCaptureRate
	if rate <= 0 {
		rate = a.cfg.CaptureRate
	}
	ch := a.cfg.RawCaptureChannels
	if ch <= 0 {
		ch = a.cfg.CaptureChannels
	}
	if rate <= 0 {
		rate = 48000
	}
	if ch <= 0 {
		ch = 1
	}

	stream, err := a.startCaptureInternal(ctx, dev, rate, ch, a.cfg.RawCaptureTransform)
	if err != nil {
		return nil, hal.AudioStreamInfo{}, err
	}
	return stream, info, nil
}

// AECReferenceConfigured reports whether an AEC reference device is configured on this controller.
func (a *Audio) AECReferenceConfigured() bool {
	return a.cfg.DirectAECPath != "" || a.cfg.AECDevice != ""
}

// AECReferenceAvailable reports whether AEC reference capture is supported and configured
// on this controller, and the controller is not closed.
// This fulfills the hal.MultichannelAudioController interface.
func (a *Audio) AECReferenceAvailable() bool {
	if !a.AECReferenceConfigured() {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state == audioStateOpen
}

// AECRuntimeAvailable reports whether the configured AEC capture stream is openable
// and ready in the current OS environment. It checks DirectAECPath / arecord and ALSA
// devices or configurations. If a custom cfg.AECProbe hook is configured,
// it delegates to the hook.
func (a *Audio) AECRuntimeAvailable() bool {
	if !a.AECReferenceAvailable() {
		return false
	}
	if a.cfg.AECProbe != nil {
		return a.cfg.AECProbe()
	}
	if a.cfg.DirectAECPath != "" {
		if a.cfg.DirectCaptureOpener != nil {
			return true
		}
		if _, err := os.Stat(a.cfg.DirectAECPath); err == nil {
			return true
		}
		if a.cfg.AECDevice == "" {
			return false
		}
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("arecord"); err != nil {
			return false
		}
		if strings.HasPrefix(a.cfg.AECDevice, "hw:") {
			if _, err := os.Stat("/proc/asound/cards"); err != nil {
				return false
			}
		} else {
			if data, err := os.ReadFile("/etc/asound.conf"); err == nil {
				if !strings.Contains(string(data), a.cfg.AECDevice) {
					return false
				}
			} else if _, err := os.Stat("/proc/asound/cards"); err != nil {
				return false
			}
		}
	}
	return true
}

// StartAECCapture starts capturing a synchronized multichannel stream containing both
// microphone signals and speaker playback loopback reference channels.
func (a *Audio) StartAECCapture(ctx context.Context) (io.ReadCloser, hal.AudioStreamInfo, error) {
	dev := a.cfg.DirectAECPath
	if dev == "" {
		dev = a.cfg.AECDevice
	}
	if dev == "" {
		return nil, hal.AudioStreamInfo{}, hal.ErrUnsupported
	}
	info := a.cfg.AECStreamInfo
	if info.Channels == 0 {
		info = hal.AudioStreamInfo{
			SampleRate: a.cfg.AECRate,
			Channels:   a.cfg.AECChannels,
			Format:     "S16_LE",
			Layout:     hal.LayoutMicsLoopback6Ch,
		}
	}
	rate := a.cfg.AECRate
	if rate <= 0 {
		rate = 48000
	}
	ch := a.cfg.AECChannels
	if ch <= 0 {
		ch = 6
	}
	stream, err := a.startCaptureInternal(ctx, dev, rate, ch, nil)
	if err != nil {
		return nil, hal.AudioStreamInfo{}, err
	}
	return stream, info, nil
}

// PlayStream plays raw PCM (S16_LE) or WAV data. WAV payloads are handed
// to aplay with the header intact so rate and channels come from the
// file; raw payloads must be described via format.
func (a *Audio) PlayStream(ctx context.Context, pcmData []byte, format string) error {
	if len(pcmData) == 0 {
		return nil
	}

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	rate := a.cfg.DefaultRate
	ch := a.cfg.DefaultCh
	var args []string
	opener, useDirect := a.directPlaybackOpener()
	if a.shouldSoftwareScale() {
		a.mu.Lock()
		if a.state != audioStateOpen {
			a.mu.Unlock()
			return hal.ErrUnavailable
		}
		volume := a.softVolume
		a.mu.Unlock()
		var err error
		if audio.IsWAV(pcmData) {
			var f audio.PCMFormat
			pcmData, f, err = audio.ScaleWAV(pcmData, volume)
			rate, ch = f.SampleRate, f.Channels
		} else {
			pcmData, err = audio.ScaleS16LE(pcmData, volume)
		}
		if err != nil {
			return err
		}
	}

	var duration time.Duration
	if audio.IsWAV(pcmData) {
		if useDirect {
			f, rawPCM, err := audio.ExtractWAVPCM(pcmData)
			if err != nil {
				return err
			}
			pcmData = rawPCM
			rate, ch = f.SampleRate, f.Channels
			if a.cfg.DuplicateMono && ch == 1 {
				pcmData = audio.MonoToStereo(pcmData)
				ch = 2
			}
			dur := time.Duration(float64(len(pcmData)) / (float64(rate) * float64(ch) * 2) * float64(time.Second))
			duration = dur + 2500*time.Millisecond
		} else {
			// aplay sniffs the RIFF header from stdin.
			args = []string{"-D", a.cfg.PlaybackDevice, "-q"}
			if f, _, dur, err := audio.ParseWAVHeader(pcmData); err == nil && dur > 0 {
				duration = dur + 2500*time.Millisecond
				rate, ch = f.SampleRate, f.Channels
			} else {
				duration = time.Duration(float64(len(pcmData))/(float64(rate)*float64(ch)*2)*float64(time.Second)) + 2500*time.Millisecond
			}
		}
	} else {
		fmt2, err := audio.ParseFormat(format, audio.PCMFormat{SampleRate: a.cfg.DefaultRate, Channels: a.cfg.DefaultCh})
		if err != nil {
			return err
		}
		rate, ch = fmt2.SampleRate, fmt2.Channels
		if len(pcmData)%(ch*2) != 0 {
			return fmt.Errorf("truncated S16_LE PCM frame")
		}
		if a.cfg.DuplicateMono && ch == 1 {
			pcmData = audio.MonoToStereo(pcmData)
			ch = 2
		}
		dur := time.Duration(float64(len(pcmData)) / (float64(rate) * float64(ch) * 2) * float64(time.Second))
		if a.cfg.WrapRawAsWAV && !useDirect {
			var err error
			pcmData, err = audio.WrapWAV(pcmData, rate, ch)
			if err != nil {
				return err
			}
			args = []string{"-D", a.cfg.PlaybackDevice, "-q"}
			duration = dur + 2500*time.Millisecond
		} else {
			args = []string{"-D", a.cfg.PlaybackDevice, "-t", "raw", "-f", "S16_LE",
				"-r", strconv.Itoa(rate), "-c", strconv.Itoa(ch), "-q"}
			duration = dur + 1500*time.Millisecond
		}
	}

	// Bound the run by the expected duration plus a safety margin so a
	// wedged aplay cannot hold the session forever.
	playCtx, playCancel := context.WithTimeout(ctx, duration)
	defer playCancel()

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	if a.current != nil {
		a.current.cancel()
	}
	s := &playbackSession{cancel: playCancel, done: make(chan struct{})}
	a.current = s
	a.mu.Unlock()
	defer func() {
		close(s.done)
		a.mu.Lock()
		if a.current == s {
			a.current = nil
		}
		a.mu.Unlock()
	}()

	a.preparePlayback(playCtx)
	if a.cfg.VolumeSettleMs > 0 {
		select {
		case <-time.After(time.Duration(a.cfg.VolumeSettleMs) * time.Millisecond):
		case <-playCtx.Done():
			if a.isClosed() {
				return hal.ErrUnavailable
			}
			return playCtx.Err()
		}
	}

	if err := playCtx.Err(); err != nil {
		if a.isClosed() {
			return hal.ErrUnavailable
		}
		return err
	}

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.mu.Unlock()

	var err error
	if useDirect {
		var readEOF atomic.Bool
		err = a.playDirect(playCtx, opener, rate, ch, bytes.NewReader(pcmData), &readEOF)
	} else {
		err = a.play(playCtx, args, bytes.NewReader(pcmData))
	}
	if err != nil {
		if a.isClosed() {
			return hal.ErrUnavailable
		}
		return err
	}
	return nil
}

// PlayReader streams audio directly from an io.Reader into aplay without
// buffering the whole payload.
//
// Ownership: r is read but never closed on success or EOF. On ctx
// cancellation (or Close/StopPlayback) r is closed if it implements
// io.Closer to unblock a pending Read — see hal.StreamAudioController for
// the full contract. The cancellation mechanics live in process.OwnedProcess,
// which wraps Stdin for exactly this purpose.
func (a *Audio) PlayReader(ctx context.Context, r io.Reader, format string) error {
	if r == nil {
		return errors.New("nil audio reader")
	}

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.inFlight.Add(1)
	a.mu.Unlock()
	defer a.inFlight.Done()

	rate := a.cfg.DefaultRate
	ch := a.cfg.DefaultCh
	var args []string
	opener, useDirect := a.directPlaybackOpener()
	isWAV := format == "audio/x-wav" || format == "audio/wav"

	if isWAV {
		args = []string{"-D", a.cfg.PlaybackDevice, "-q"}
	} else {
		fmt2, err := audio.ParseFormat(format, audio.PCMFormat{SampleRate: a.cfg.DefaultRate, Channels: a.cfg.DefaultCh})
		if err != nil {
			return err
		}
		rate, ch = fmt2.SampleRate, fmt2.Channels
		if a.cfg.DuplicateMono && ch == 1 {
			mono := &monoStereoReader{src: r}
			if closer, ok := r.(io.Closer); ok {
				r = struct {
					io.Reader
					io.Closer
				}{mono, closer}
			} else {
				r = mono
			}
			ch = 2
		}
		args = []string{"-D", a.cfg.PlaybackDevice, "-t", "raw", "-f", "S16_LE",
			"-r", strconv.Itoa(rate), "-c", strconv.Itoa(ch), "-q"}
	}

	playCtx, playCancel := context.WithCancel(ctx)
	defer playCancel()

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	if a.current != nil {
		a.current.cancel()
	}
	s := &playbackSession{cancel: playCancel, done: make(chan struct{})}
	a.current = s
	a.mu.Unlock()
	defer func() {
		close(s.done)
		a.mu.Lock()
		if a.current == s {
			a.current = nil
		}
		a.mu.Unlock()
	}()

	a.preparePlayback(playCtx)
	if a.cfg.VolumeSettleMs > 0 {
		select {
		case <-time.After(time.Duration(a.cfg.VolumeSettleMs) * time.Millisecond):
		case <-playCtx.Done():
			if a.isClosed() {
				return hal.ErrUnavailable
			}
			return playCtx.Err()
		}
	}

	if err := playCtx.Err(); err != nil {
		if a.isClosed() {
			return hal.ErrUnavailable
		}
		return err
	}

	a.mu.Lock()
	if a.state != audioStateOpen {
		a.mu.Unlock()
		return hal.ErrUnavailable
	}
	a.mu.Unlock()

	runCtx := playCtx
	var (
		eofReached    atomic.Bool
		drainTimedOut atomic.Bool
		drainTimer    *time.Timer
		drainMu       sync.Mutex
	)
	if a.cfg.PostEOFDrainTimeout > 0 {
		var runCancel context.CancelFunc
		runCtx, runCancel = context.WithCancel(playCtx)
		defer runCancel()

		defer func() {
			drainMu.Lock()
			if drainTimer != nil {
				drainTimer.Stop()
			}
			drainMu.Unlock()
		}()

		onEOF := func() {
			if eofReached.CompareAndSwap(false, true) {
				drainMu.Lock()
				drainTimer = time.AfterFunc(a.cfg.PostEOFDrainTimeout, func() {
					drainTimedOut.Store(true)
					runCancel()
				})
				drainMu.Unlock()
			}
		}

		notifyR := &eofNotifyReader{r: r, onEOF: onEOF}
		if closer, ok := r.(io.Closer); ok {
			r = struct {
				io.Reader
				io.Closer
			}{notifyR, closer}
		} else {
			r = notifyR
		}
	}

	var err error
	if useDirect {
		var readEOF atomic.Bool
		origCloser, hasCloser := r.(io.Closer)
		done := make(chan struct{})
		if hasCloser {
			go func() {
				select {
				case <-runCtx.Done():
					if !readEOF.Load() {
						_ = origCloser.Close()
					}
				case <-done:
				}
			}()
		}
		streamR := r
		if isWAV {
			var f audio.PCMFormat
			f, streamR, err = audio.StripWAVReader(r)
			if err != nil {
				readEOF.Store(true)
				close(done)
				if runCtx.Err() != nil {
					if a.isClosed() {
						return hal.ErrUnavailable
					}
					return runCtx.Err()
				}
				return err
			}
			rate, ch = f.SampleRate, f.Channels
			if a.cfg.DuplicateMono && ch == 1 {
				streamR = &monoStereoReader{src: streamR}
				ch = 2
			}
		}
		err = a.playDirect(runCtx, opener, rate, ch, streamR, &readEOF)
		readEOF.Store(true)
		close(done)
	} else {
		err = a.play(runCtx, args, r)
	}
	if err != nil {
		if a.isClosed() {
			return hal.ErrUnavailable
		}
		if drainTimedOut.Load() && eofReached.Load() && playCtx.Err() == nil && !a.isClosed() {
			return fmt.Errorf("alsa: aplay did not complete within %v after input EOF: %w",
				a.cfg.PostEOFDrainTimeout, context.DeadlineExceeded)
		}
		return err
	}
	return nil
}

func (a *Audio) playDirect(ctx context.Context, opener func(context.Context, DirectPCMConfig) (io.WriteCloser, error), rate, ch int, r io.Reader, readEOF *atomic.Bool) error {
	w, err := opener(ctx, DirectPCMConfig{
		Path:         a.cfg.DirectPlaybackPath,
		Rate:         rate,
		Channels:     ch,
		PeriodFrames: a.cfg.DirectPlaybackPeriodFrames,
		Periods:      a.cfg.DirectPlaybackPeriods,
	})
	if err != nil {
		return err
	}
	done := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			_ = w.Close()
			if c, ok := r.(io.Closer); ok && (readEOF == nil || !readEOF.Load()) {
				_ = c.Close()
			}
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-watcherDone
		_ = w.Close()
	}()

	frameSize := ch * 2
	if frameSize <= 0 {
		frameSize = 2
	}
	bufSize := (4096 / frameSize) * frameSize
	if bufSize < frameSize {
		bufSize = frameSize
	}
	buf := make([]byte, bufSize)
	if _, err := io.CopyBuffer(w, r, buf); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if readEOF != nil {
		readEOF.Store(true)
	}
	if dr, ok := w.(interface{ Drain() error }); ok {
		if err := dr.Drain(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
	return nil
}

func (a *Audio) play(ctx context.Context, args []string, input io.Reader) error {
	// aplay closes the ALSA PCM on SIGTERM. A direct SIGKILL leaves
	// Station Lite's dmix IPC behind and can stall the next playback.
	return a.proc.Run(ctx, process.Spec{
		Name: "aplay", Args: args, Stdin: input, TerminateGrace: 250 * time.Millisecond,
	})
}

func (a *Audio) preparePlayback(ctx context.Context) {
	a.muteMu.Lock()
	defer a.muteMu.Unlock()
	if a.userMuted || ctx.Err() != nil {
		return
	}
	unmute := func(control, value string) {
		mixCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, _ = a.runMixer(mixCtx, "amixer", "sset", control, value)
	}
	for _, c := range a.muteControls() {
		unmute(c, a.muteAction(false))
	}
	for _, u := range a.cfg.PreplayUnmute {
		unmute(u.Control, u.Value)
	}
	if km := a.resolveKernelMixer(); km != nil {
		for _, u := range a.cfg.KernelUnmuteControls {
			_ = km.SetInt(u.Control, u.Value)
		}
		if len(a.cfg.KernelMuteControls) > 0 && km.HasControl(a.cfg.KernelMuteControls[0]) {
			_ = km.SetMuted(a.cfg.KernelMuteControls, a.cfg.KernelMuteInverted, false)
		}
	}
}

// StopPlayback joins the session that was current when Stop was called.
func (a *Audio) StopPlayback() error {
	a.mu.Lock()
	s := a.current
	if s != nil {
		s.cancel()
	}
	a.mu.Unlock()
	if s != nil {
		<-s.done
	}
	return nil
}

// Close releases all audio resources, terminates active playback, cancels in-flight
// operations, and reaps all running capture sessions. Close is idempotent.
// A single unified deadline (cfg.CloseTimeout, default 3s) bounds the entire shutdown.
func (a *Audio) Close() error {
	a.mu.Lock()
	if a.state == audioStateClosed {
		err := a.closeErr
		a.mu.Unlock()
		return err
	}
	if a.state == audioStateClosing {
		done := a.closeDone
		a.mu.Unlock()
		timeout := a.cfg.CloseTimeout
		if timeout <= 0 {
			timeout = 3 * time.Second
		}
		select {
		case <-done:
			a.mu.Lock()
			err := a.closeErr
			a.mu.Unlock()
			return err
		case <-time.After(timeout):
			return fmt.Errorf("audio close: timeout waiting for ongoing shutdown after %v", timeout)
		}
	}

	a.state = audioStateClosing
	a.cancel() // cancel all in-flight operations (SetVolume, SetMuted, Volume, IsMuted, PlayStream, startCapture)

	sessions := make([]*captureSession, 0, len(a.captures))
	for s := range a.captures {
		sessions = append(sessions, s)
	}
	a.captures = make(map[*captureSession]struct{})
	if a.current != nil {
		a.current.cancel()
		a.current = nil
	}
	doneChan := a.closeDone
	a.mu.Unlock()

	timeout := a.cfg.CloseTimeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	internalDone := make(chan struct{})
	var errs []error
	var errsMu sync.Mutex

	go func() {
		defer close(internalDone)

		for _, s := range sessions {
			if s.cancel != nil {
				s.cancel()
			}
			if s.closer != nil {
				if err := s.closer.Close(); err != nil {
					errsMu.Lock()
					errs = append(errs, err)
					errsMu.Unlock()
				}
			}
		}

		if err := a.proc.Stop(); err != nil {
			errsMu.Lock()
			errs = append(errs, err)
			errsMu.Unlock()
		}

		a.inFlight.Wait()

		a.kernelMixerMu.Lock()
		km := a.kernelMixer
		a.kernelMixer = nil
		a.kernelMixerMu.Unlock()
		if km != nil {
			if err := km.Close(); err != nil {
				errsMu.Lock()
				errs = append(errs, err)
				errsMu.Unlock()
			}
		}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var finalErr error
	select {
	case <-internalDone:
		errsMu.Lock()
		finalErr = errors.Join(errs...)
		errsMu.Unlock()

		a.mu.Lock()
		a.state = audioStateClosed
		a.closeErr = finalErr
		close(doneChan)
		a.mu.Unlock()

	case <-timer.C:
		timeoutErr := fmt.Errorf("audio close: timeout waiting for resources after %v", timeout)
		errsMu.Lock()
		errs = append(errs, timeoutErr)
		finalErr = errors.Join(errs...)
		errsMu.Unlock()

		a.mu.Lock()
		a.closeErr = finalErr
		a.mu.Unlock()

		go func() {
			<-internalDone
			a.mu.Lock()
			a.state = audioStateClosed
			errsMu.Lock()
			a.closeErr = errors.Join(errs...)
			errsMu.Unlock()
			close(doneChan)
			a.mu.Unlock()
		}()
	}

	return finalErr
}

// PlayChime renders a named feedback tone ("activation", "cancel",
// "error"; anything else maps to the model's default).
func (a *Audio) PlayChime(ctx context.Context, name string) error {
	var c audio.Chime
	switch strings.ToLower(name) {
	case "cancel":
		c = audio.ChimeCancel
	case "error":
		c = audio.ChimeError
	default:
		c = a.cfg.Chime
	}
	pcm := audio.GenerateChime(c)
	return a.PlayStream(ctx, pcm, fmt.Sprintf("audio/x-pcm;rate=%d;channels=2", audio.ChimeSampleRate))
}

var (
	_ hal.AudioFormatsController = (*Audio)(nil)
	_ hal.AudioStateController   = (*Audio)(nil)
)

// AudioState reports live playback/capture activity, mixer volume, mute,
// and whether software volume scaling is currently active.
func (a *Audio) AudioState() hal.AudioState {
	a.mu.Lock()
	open := a.state == audioStateOpen
	playing := a.current != nil
	activeCap := len(a.captures)
	a.mu.Unlock()
	if !open {
		return hal.AudioState{
			MuteMode: hal.MuteModeUnavailable,
		}
	}
	ms := a.MuteStatus()
	softMixer := a.shouldSoftwareScale()
	sharedKnown := a.cfg.SharedOutputMixer && !softMixer
	out := hal.AudioState{
		PlaybackAvailable:     a.PlaybackAvailable(),
		Playing:               playing,
		CaptureAvailable:      a.CaptureAvailable(),
		ActiveCaptures:        activeCap,
		MuteAvailable:         a.MuteAvailable(),
		HardwareMuteAvailable: a.HardwareMuteAvailable(),
		SoftwareMuteActive:    ms.Software,
		MuteMode:              ms.Mode,
		MuteRequested:         ms.Requested,
		MuteError:             ms.Error,
		Muted:                 ms.Muted,
		MuteKnown:             ms.Known,
		SoftwareMixerActive:   softMixer,
		MixerTopologyKnown:    sharedKnown,
		SharedOutputMixer:     sharedKnown,
	}
	if v, err := a.Volume(); err == nil {
		out.Volume = v
		out.VolumeKnown = true
	}
	return out
}

// AudioFormats reports the playback, capture, mute, mic gain, and multichannel
// capabilities configured for this station audio driver.
func (a *Audio) AudioFormats() hal.AudioFormatCapabilities {
	playRate := a.cfg.DefaultRate
	if playRate <= 0 {
		playRate = 48000
	}
	playCh := a.cfg.DefaultCh
	if playCh <= 0 {
		playCh = 2
	}
	capAvail := a.cfg.CaptureDevice != "" || a.cfg.DirectCapturePath != "" || a.cfg.DirectCaptureOpener != nil
	capRate := a.cfg.CaptureOutputRate
	if capRate <= 0 {
		capRate = a.cfg.CaptureRate
	}
	if capRate <= 0 && capAvail {
		capRate = 16000
	}
	capCh := a.cfg.CaptureOutputChannels
	if capCh <= 0 {
		capCh = a.cfg.CaptureChannels
	}
	if capCh <= 0 && capAvail {
		capCh = 1
	}
	muteMode := hal.MuteModeUnsupported
	if a.hasHardwareMute() {
		muteMode = hal.MuteModeHardware
	} else if a.hasSystemVolumeMuteFallback() {
		muteMode = hal.MuteModeSoftwareVolume
	}
	sharedKnown := a.cfg.SharedOutputMixer && !a.shouldSoftwareScale()
	out := hal.AudioFormatCapabilities{
		PlaybackAvailable:     a.cfg.PlaybackDevice != "" || a.cfg.DirectPlaybackPath != "" || a.cfg.DirectPlaybackOpener != nil,
		CaptureAvailable:      capAvail,
		MuteAvailable:         a.MuteAvailable(),
		HardwareMuteAvailable: a.hasHardwareMute(),
		MuteMode:              muteMode,
		MixerTopologyKnown:    sharedKnown,
		SharedOutputMixer:     sharedKnown,
		MicGainAvailable:      strings.TrimSpace(a.cfg.MicGainControl) != "" && a.cfg.MicGainMax > a.cfg.MicGainMin,
		Multichannel:          a.cfg.RawStreamInfo.Channels > 0,
		AECReference:          a.AECReferenceAvailable(),
	}
	if out.PlaybackAvailable {
		out.PlaybackRate = playRate
		out.PlaybackChannels = playCh
		out.PlaybackFormat = "S16_LE"
	}
	if out.CaptureAvailable {
		out.CaptureRate = capRate
		out.CaptureChannels = capCh
		out.CaptureFormat = "S16_LE"
	}
	if a.cfg.RawStreamInfo.Channels > 0 {
		info := a.cfg.RawStreamInfo
		out.RawStreamInfo = &info
	}
	return out
}
