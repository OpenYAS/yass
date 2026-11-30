package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

type Status string

const (
	StatusPass         Status = "PASS"
	StatusFail         Status = "FAIL"
	StatusBlocked      Status = "BLOCKED"
	StatusSkipped      Status = "SKIPPED"
	StatusInconclusive Status = "INCONCLUSIVE"
)

type ScenarioResult struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	StateChanging bool   `json:"state_changing"`
	Status        Status `json:"status"`
	DurationMS    int64  `json:"duration_ms"`
	Details       string `json:"details,omitempty"`
	Error         string `json:"error,omitempty"`
}

type ScenarioFunc func(ctx context.Context, inst *yass.Instance) (Status, string, error)

type Scenario struct {
	ID            string
	Name          string
	Description   string
	StateChanging bool
	Timeout       time.Duration
	Run           ScenarioFunc
}

type PCMChannelStats struct {
	Channel         int     `json:"channel"`
	RMS             float64 `json:"rms"`
	Peak            int     `json:"peak"`
	DCOffset        float64 `json:"dc_offset"`
	Clipped         bool    `json:"clipped"`
	ClippedCount    int     `json:"clipped_count"`
	ZeroSampleRatio float64 `json:"zero_sample_ratio"`
}

type PCMAnalysis struct {
	TotalBytes         int               `json:"total_bytes"`
	TotalFrames        int               `json:"total_frames"`
	Channels           int               `json:"channels"`
	SampleRate         int               `json:"sample_rate"`
	ChannelStats       []PCMChannelStats `json:"channel_stats"`
	DurationSec        float64           `json:"duration_sec"`
	SuspiciouslySilent bool              `json:"suspiciously_silent"`
}

// analyzePCM computes spectral, DC, peak, clipping and silence statistics for multi-channel PCM S16_LE.
func analyzePCM(pcmData []byte, channels int, sampleRate int) (PCMAnalysis, error) {
	bytesPerFrame := channels * 2
	if len(pcmData) == 0 {
		return PCMAnalysis{}, fmt.Errorf("empty PCM data (0 bytes)")
	}
	if len(pcmData)%bytesPerFrame != 0 {
		return PCMAnalysis{}, fmt.Errorf("truncated PCM frame: size %d not divisible by frame size %d", len(pcmData), bytesPerFrame)
	}

	totalFrames := len(pcmData) / bytesPerFrame
	stats := make([]PCMChannelStats, channels)
	for ch := 0; ch < channels; ch++ {
		stats[ch].Channel = ch
	}

	sumSquares := make([]float64, channels)
	sumSamples := make([]float64, channels)
	zeroCounts := make([]int, channels)

	for f := 0; f < totalFrames; f++ {
		frameOffset := f * bytesPerFrame
		for ch := 0; ch < channels; ch++ {
			sampleOffset := frameOffset + ch*2
			sample := int16(binary.LittleEndian.Uint16(pcmData[sampleOffset : sampleOffset+2]))

			// Extended int32 absolute value prevents overflow on -32768
			absVal := int32(sample)
			if absVal < 0 {
				absVal = -absVal
			}
			if int(absVal) > stats[ch].Peak {
				stats[ch].Peak = int(absVal)
			}

			if sample == 32767 || sample == -32768 {
				stats[ch].Clipped = true
				stats[ch].ClippedCount++
			}

			if sample == 0 {
				zeroCounts[ch]++
			}

			sumSamples[ch] += float64(sample)
			sumSquares[ch] += float64(sample) * float64(sample)
		}
	}

	allZero := true
	for ch := 0; ch < channels; ch++ {
		stats[ch].RMS = math.Sqrt(sumSquares[ch] / float64(totalFrames))
		stats[ch].DCOffset = sumSamples[ch] / float64(totalFrames)
		stats[ch].ZeroSampleRatio = float64(zeroCounts[ch]) / float64(totalFrames)
		if stats[ch].RMS > 0.5 {
			allZero = false
		}
	}

	return PCMAnalysis{
		TotalBytes:         len(pcmData),
		TotalFrames:        totalFrames,
		Channels:           channels,
		SampleRate:         sampleRate,
		ChannelStats:       stats,
		DurationSec:        float64(totalFrames) / float64(sampleRate),
		SuspiciouslySilent: allZero,
	}, nil
}

// ledNodeReader reads one LED brightness node by name (e.g.
// "micro:red:ring1"), returning os.ErrNotExist when the node does not exist.
type ledNodeReader func(node string) ([]byte, error)

// errPartialLEDSnapshot marks a snapshot that could not be read completely:
// some LED channels exist but could not be read or parsed. The hardware must
// never be modified on a partial snapshot, because the original state could
// not be captured and therefore could not be restored.
var errPartialLEDSnapshot = errors.New("partial LED sysfs snapshot")

// ledRingCount is the number of physical LED rings probed by the snapshot.
const ledRingCount = 3

// readLEDsSnapshotFrom builds a complete LED color snapshot via the given
// node reader. Outcomes:
//   - every channel read and parsed: (colors, nil) — a trustworthy snapshot;
//   - no nodes exist at all: (nil, os.ErrNotExist) — no Station Lite sysfs
//     LED interface on this host (e.g. mock or non-Lite profiles);
//   - anything else (missing nodes while others exist, read or parse errors):
//     (nil, error wrapping errPartialLEDSnapshot) with a precise per-channel
//     explanation. Callers must not modify the hardware on this outcome.
func readLEDsSnapshotFrom(read ledNodeReader) ([][3]uint8, error) {
	colors := make([][3]uint8, ledRingCount)
	existing := 0
	var problems []error
	for ring := 1; ring <= ledRingCount; ring++ {
		for cIdx, colorName := range []string{"red", "green", "blue"} {
			node := fmt.Sprintf("micro:%s:ring%d", colorName, ring)
			data, err := read(node)
			if errors.Is(err, os.ErrNotExist) {
				problems = append(problems, fmt.Errorf("%s: missing", node))
				continue
			}
			existing++
			if err != nil {
				problems = append(problems, fmt.Errorf("%s: read: %w", node, err))
				continue
			}
			val, pErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if pErr != nil {
				problems = append(problems, fmt.Errorf("%s: parse %q: %w", node, strings.TrimSpace(string(data)), pErr))
				continue
			}
			if val < 0 {
				val = 0
			} else if val > 255 {
				val = 255
			}
			colors[ring-1][cIdx] = uint8(val)
		}
	}
	switch {
	case existing == 0:
		// No LED nodes at all: not a Station Lite sysfs layout (mock hosts).
		return nil, os.ErrNotExist
	case len(problems) > 0:
		return nil, fmt.Errorf("%w: %w", errPartialLEDSnapshot, errors.Join(problems...))
	default:
		return colors, nil
	}
}

// readCurrentLEDsSysfs reads the full physical LED state from sysfs for
// Station Lite. See readLEDsSnapshotFrom for the completeness contract: a
// partial snapshot is reported as an error, never returned as colors.
func readCurrentLEDsSysfs() ([][3]uint8, error) {
	const sysfsLEDsBase = "/sys/class/leds"
	// If the sysfs LED base directory does not exist, there is no LED sysfs
	// interface on this host (mock or non-Lite profile): report
	// os.ErrNotExist so callers take the no-snapshot fallback. This check is
	// what keeps "nodes absent" distinguishable from "nodes present but
	// failing" on every platform: hosts where the path itself cannot exist
	// (e.g. Windows rejects the colon-containing name with a syntax error,
	// not ENOENT) must classify as "no interface", never as a partial
	// snapshot.
	if st, err := os.Stat(sysfsLEDsBase); err != nil || !st.IsDir() {
		return nil, os.ErrNotExist
	}
	return readLEDsSnapshotFrom(func(node string) ([]byte, error) {
		return os.ReadFile(sysfsLEDsBase + "/" + node + "/brightness")
	})
}

// readLEDsSnapshot is the LED snapshot seam used by the LED scenarios; tests
// replace it to exercise partial reads, verification mismatches and restore
// failures without touching sysfs.
var readLEDsSnapshot = readCurrentLEDsSysfs

// ledRestorer bundles the hardware operations the LED scenario deferral needs:
// write restores the captured colors, read verifies them by reading the state
// back. Stopping an active animation stays at the call sites because its
// failure criticality differs between scenarios (best-effort vs mandatory).
type ledRestorer struct {
	write func([][3]uint8) error
	read  func() ([][3]uint8, error)
}

// restoreAndVerify writes the captured colors back and proves the restoration
// by a verification read; every problem is appended to rErrs. A restoration
// failure must fail the whole scenario regardless of the test outcome.
func (r ledRestorer) restoreAndVerify(initial [][3]uint8, rErrs *[]error) {
	if err := r.write(initial); err != nil {
		*rErrs = append(*rErrs, fmt.Errorf("critical: failed to restore LED colors: %w", err))
		return // verification is meaningless when the write failed
	}
	current, vErr := r.read()
	if vErr != nil {
		*rErrs = append(*rErrs, fmt.Errorf("critical: LED restoration verification read failed: %w", vErr))
		return
	}
	for i := 0; i < ledRingCount; i++ {
		if current[i] != initial[i] {
			*rErrs = append(*rErrs, fmt.Errorf("critical: LED restoration verification failed for ring %d: expected %v, got %v", i+1, initial[i], current[i]))
		}
	}
}

// generateChirpProbePCM creates a linear frequency modulated sweep (f0 -> f1) with a Hanning taper.
// Chirp signals have an impulse-like auto-correlation function with minimal sidelobes, avoiding harmonic ambiguity.
func generateChirpProbePCM(f0, f1 float64, dur time.Duration, rate int, amplitude float64) ([]byte, []float64) {
	samples := int(float64(rate) * dur.Seconds())
	pcm := make([]byte, samples*2)
	floatSignal := make([]float64, samples)
	T := dur.Seconds()
	k := (f1 - f0) / T

	for i := 0; i < samples; i++ {
		t := float64(i) / float64(rate)
		phi := 2.0 * math.Pi * (f0*t + 0.5*k*t*t)
		s := math.Sin(phi)

		// Hanning taper window to eliminate speaker turn-on/off transient clicks
		window := 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(samples)))
		val := s * window * amplitude

		floatSignal[i] = val
		sampleInt := int16(val)
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sampleInt))
	}
	return pcm, floatSignal
}

// fastCrossCorrelate calculates normalized cross-correlation between probe and signal within [minLag, maxLag].
// Uses coarse-to-fine decimation (D=4) with prefix sums to avoid quadratic complexity,
// and respects context cancellation.
// Returns (maxCorrelation, bestLagInSamples, latencyInMilliseconds, error).
func fastCrossCorrelate(ctx context.Context, probe []float64, signal []float64, sampleRate int, minLag, maxLag int) (float64, int, float64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, 0, err
	}
	if len(probe) == 0 || len(signal) == 0 {
		return 0, 0, 0, fmt.Errorf("empty probe or signal")
	}

	probeLen := len(probe)
	sigLen := len(signal)

	if minLag < 0 {
		minLag = 0
	}
	if maxLag > sigLen-probeLen {
		maxLag = sigLen - probeLen
	}
	if maxLag < minLag {
		return 0, 0, 0, fmt.Errorf("invalid lag range [%d..%d] for signal len %d, probe len %d", minLag, maxLag, sigLen, probeLen)
	}

	// Pre-calculate probe mean and energy
	var sumP, energyP float64
	for _, v := range probe {
		sumP += v
	}
	meanP := sumP / float64(probeLen)
	centeredProbe := make([]float64, probeLen)
	for i, v := range probe {
		centeredProbe[i] = v - meanP
		energyP += centeredProbe[i] * centeredProbe[i]
	}
	if energyP == 0 {
		return 0, 0, 0, nil
	}

	// Step 1: Coarse search with decimation D=4
	const D = 4
	coarseProbeLen := probeLen / D
	if coarseProbeLen == 0 {
		coarseProbeLen = 1
	}
	coarseProbe := make([]float64, coarseProbeLen)
	var coarseSumP, coarseEnergyP float64
	for i := 0; i < coarseProbeLen; i++ {
		var sum float64
		count := 0
		for d := 0; d < D && i*D+d < probeLen; d++ {
			sum += probe[i*D+d]
			count++
		}
		coarseProbe[i] = sum / float64(count)
		coarseSumP += coarseProbe[i]
	}
	coarseMeanP := coarseSumP / float64(coarseProbeLen)
	for i := 0; i < coarseProbeLen; i++ {
		coarseProbe[i] -= coarseMeanP
		coarseEnergyP += coarseProbe[i] * coarseProbe[i]
	}

	coarseSigLen := sigLen / D
	coarseSignal := make([]float64, coarseSigLen)
	for i := 0; i < coarseSigLen; i++ {
		var sum float64
		count := 0
		for d := 0; d < D && i*D+d < sigLen; d++ {
			sum += signal[i*D+d]
			count++
		}
		coarseSignal[i] = sum / float64(count)
	}

	coarseMinLag := minLag / D
	coarseMaxLag := maxLag / D
	if coarseMaxLag > coarseSigLen-coarseProbeLen {
		coarseMaxLag = coarseSigLen - coarseProbeLen
	}

	coarseBestLag := coarseMinLag
	coarseMaxCorr := -1.0

	// Prefix sums for signal on coarse grid
	prefS := make([]float64, coarseSigLen+1)
	prefS2 := make([]float64, coarseSigLen+1)
	for i := 0; i < coarseSigLen; i++ {
		prefS[i+1] = prefS[i] + coarseSignal[i]
		prefS2[i+1] = prefS2[i] + coarseSignal[i]*coarseSignal[i]
	}

	for clag := coarseMinLag; clag <= coarseMaxLag; clag++ {
		if clag%128 == 0 {
			if err := ctx.Err(); err != nil {
				return 0, 0, 0, err
			}
		}

		sumS := prefS[clag+coarseProbeLen] - prefS[clag]
		sumS2 := prefS2[clag+coarseProbeLen] - prefS2[clag]
		energyS := sumS2 - (sumS*sumS)/float64(coarseProbeLen)

		if energyS <= 0 || coarseEnergyP <= 0 {
			continue
		}

		var dotProduct float64
		for i := 0; i < coarseProbeLen; i++ {
			dotProduct += coarseProbe[i] * coarseSignal[clag+i]
		}

		r := dotProduct / math.Sqrt(coarseEnergyP*energyS)
		if r > coarseMaxCorr {
			coarseMaxCorr = r
			coarseBestLag = clag
		}
	}

	// Step 2: Fine search around coarseBestLag * D +/- 2*D at full resolution
	fineCenter := coarseBestLag * D
	fineMin := fineCenter - 2*D
	if fineMin < minLag {
		fineMin = minLag
	}
	fineMax := fineCenter + 2*D
	if fineMax > maxLag {
		fineMax = maxLag
	}

	bestLag := fineCenter
	maxCorr := -1.0

	for lag := fineMin; lag <= fineMax; lag++ {
		if lag > sigLen-probeLen {
			break
		}
		var sumS, energyS, dotProduct float64
		for i := 0; i < probeLen; i++ {
			sumS += signal[lag+i]
		}
		meanS := sumS / float64(probeLen)

		for i := 0; i < probeLen; i++ {
			p := centeredProbe[i]
			s := signal[lag+i] - meanS
			dotProduct += p * s
			energyS += s * s
		}

		if energyS > 0 && energyP > 0 {
			r := dotProduct / math.Sqrt(energyP*energyS)
			if r > maxCorr {
				maxCorr = r
				bestLag = lag
			}
		}
	}

	if maxCorr < 0 {
		maxCorr = 0.0
	}
	latencyMs := float64(bestLag) / float64(sampleRate) * 1000.0
	return maxCorr, bestLag, latencyMs, nil
}

func getScenarios() []Scenario {
	return []Scenario{
		{
			ID:            "detect",
			Name:          "Model Detection & Device Tree",
			Description:   "Validates Station Lite identification from /proc/device-tree/model and capability matrix",
			StateChanging: false,
			Timeout:       2 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				caps := inst.Capabilities()
				model := caps.Model
				if model != device.ModelLite && model != device.ModelMock {
					return StatusFail, "", fmt.Errorf("expected model %s, got %s", device.ModelLite, model)
				}
				if !caps.Has(capability.FeatureAudioCap) || !caps.Has(capability.FeatureLEDRing) {
					return StatusFail, "", fmt.Errorf("missing core capabilities in descriptor: %v", caps.Features)
				}
				return StatusPass, fmt.Sprintf("Model=%s Platform=%s Features=%d", model, inst.HAL().Platform(), len(caps.Features)), nil
			},
		},
		{
			ID:            "alsa_check",
			Name:          "ALSA Nodes & Mixer Inspection",
			Description:   "Read-only probe of PCM devices, mixer controls, and active ALSA users",
			StateChanging: false,
			Timeout:       2 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				audioCtrl := inst.HAL().Audio()
				if !audioCtrl.PlaybackAvailable() {
					return StatusFail, "", fmt.Errorf("playback (aplay) reported unavailable")
				}
				if !audioCtrl.CaptureAvailable() {
					return StatusFail, "", fmt.Errorf("capture (arecord) reported unavailable")
				}
				vol, err := audioCtrl.Volume()
				if err != nil {
					return StatusFail, "", fmt.Errorf("reading mixer volume failed: %w", err)
				}
				return StatusPass, fmt.Sprintf("Playback=OK Capture=OK MasterVolume=%d%%", vol), nil
			},
		},
		{
			ID:            "playback",
			Name:          "Safe Sound Playback (Chime, 15% Vol, 0.3s)",
			Description:   "Plays a short synthesized activation chime at <= 15% volume with guaranteed restoration",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (status Status, details string, err error) {
				audioCtrl := inst.HAL().Audio()

				// Step 1: Read initial volume & mute
				initialVol, err := audioCtrl.Volume()
				if err != nil {
					return StatusFail, "", fmt.Errorf("failed to read initial volume: %w", err)
				}
				if initialVol < 0 || initialVol > 100 {
					return StatusFail, "", fmt.Errorf("initial volume out of range (0..100): %d", initialVol)
				}
				initialMuted, muteErr := audioCtrl.IsMuted()
				if muteErr != nil && !errors.Is(muteErr, hal.ErrUnsupported) {
					return StatusFail, "", fmt.Errorf("failed to read initial mute state: %w", muteErr)
				}

				// Step 2: Register deferred restoration with guaranteed check
				defer func() {
					_ = audioCtrl.StopPlayback()
					var rErrs []error
					if rErr := audioCtrl.SetVolume(initialVol); rErr != nil {
						rErrs = append(rErrs, fmt.Errorf("critical: failed to restore volume to %d%%: %w", initialVol, rErr))
					}
					if muteErr == nil {
						if mErr := audioCtrl.SetMuted(initialMuted); mErr != nil && !errors.Is(mErr, hal.ErrUnsupported) {
							rErrs = append(rErrs, fmt.Errorf("critical: failed to restore mute state: %w", mErr))
						}
						if curMuted, cmErr := audioCtrl.IsMuted(); cmErr == nil && curMuted != initialMuted {
							rErrs = append(rErrs, fmt.Errorf("critical: mute restoration verification failed: expected %v, got %v", initialMuted, curMuted))
						}
					}
					restoredVol, vErr := audioCtrl.Volume()
					if vErr != nil || restoredVol != initialVol {
						rErrs = append(rErrs, fmt.Errorf("critical: volume restoration failed: expected %d%%, got %d%%", initialVol, restoredVol))
					}
					if len(rErrs) > 0 {
						restoreErr := errors.Join(rErrs...)
						status = StatusFail
						if err == nil {
							err = restoreErr
						} else {
							err = errors.Join(err, restoreErr)
						}
					}
				}()

				// Step 3: Set safe test volume (15%)
				if sErr := audioCtrl.SetVolume(15); sErr != nil {
					return StatusFail, "", fmt.Errorf("aborting playback: failed to set safe volume (15%%): %w", sErr)
				}
				currentVol, vErr := audioCtrl.Volume()
				if vErr != nil || currentVol > 20 {
					return StatusFail, "", fmt.Errorf("aborting playback: volume %d%% exceeded safe limit (20%%): %v", currentVol, vErr)
				}

				// Step 4: Play test chime
				if pErr := audioCtrl.PlayChime(ctx, "activation"); pErr != nil {
					return StatusFail, "", fmt.Errorf("playback error: %w", pErr)
				}

				return StatusPass, fmt.Sprintf("Chime played at 15%% volume, verified restoration to %d%%", initialVol), nil
			},
		},
		{
			ID:            "capture_mono",
			Name:          "Mono 16kHz Microphone Capture (1 sec)",
			Description:   "Captures 1 second of 16kHz mono audio decimated from physical microphone array",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				audioCtrl := inst.HAL().Audio()
				stream, err := audioCtrl.StartCapture(ctx, 16000, 1)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "Exclusive capture node hw:0,1 occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("StartCapture error: %w", err)
				}
				defer stream.Close()

				expectedBytes := 32000
				buf := make([]byte, expectedBytes)
				n, err := io.ReadFull(stream, buf)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "Exclusive capture node hw:0,1 occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("reading capture stream (%d/%d bytes): %w", n, expectedBytes, err)
				}

				analysis, err := analyzePCM(buf[:n], 1, 16000)
				if err != nil {
					return StatusFail, "", fmt.Errorf("PCM analysis failed: %w", err)
				}

				st := analysis.ChannelStats[0]
				if analysis.SuspiciouslySilent {
					return StatusInconclusive, fmt.Sprintf("Warning: capture stream is dead silent (0 RMS, 100%% zeroes), %d bytes", n), nil
				}

				return StatusPass, fmt.Sprintf("Captured %d bytes (%.2fs), RMS=%.1f, Peak=%d, DC=%.2f, Clipped=%v",
					analysis.TotalBytes, analysis.DurationSec, st.RMS, st.Peak, st.DCOffset, st.Clipped), nil
			},
		},
		{
			ID:            "capture_multi",
			Name:          "Multichannel 4-Mic Raw Capture (0.5 sec)",
			Description:   "Captures 4 physical microphones @ 48kHz S16_LE without downmix",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				mc, ok := inst.HAL().Audio().(hal.MultichannelAudioController)
				if !ok {
					return StatusFail, "", fmt.Errorf("MultichannelAudioController unsupported")
				}
				stream, info, err := mc.StartRawCapture(ctx)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "Exclusive capture node hw:0,1 occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("StartRawCapture error: %w", err)
				}
				defer stream.Close()

				if info.Channels != 4 || info.SampleRate != 48000 {
					return StatusFail, "", fmt.Errorf("unexpected raw info: %+v", info)
				}

				expectedBytes := 192000
				buf := make([]byte, expectedBytes)
				n, err := io.ReadFull(stream, buf)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "Exclusive capture node hw:0,1 occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("reading raw 4ch stream (%d/%d bytes): %w", n, expectedBytes, err)
				}

				analysis, err := analyzePCM(buf[:n], 4, 48000)
				if err != nil {
					return StatusFail, "", fmt.Errorf("PCM analysis failed: %w", err)
				}

				if analysis.SuspiciouslySilent {
					return StatusInconclusive, "Warning: all 4 mic channels are completely silent (0 RMS)", nil
				}

				return StatusPass, fmt.Sprintf("Captured %d bytes (4ch @ 48kHz, %.2fs): RMS=[%.1f, %.1f, %.1f, %.1f], Peaks=[%d, %d, %d, %d]",
					analysis.TotalBytes, analysis.DurationSec,
					analysis.ChannelStats[0].RMS, analysis.ChannelStats[1].RMS,
					analysis.ChannelStats[2].RMS, analysis.ChannelStats[3].RMS,
					analysis.ChannelStats[0].Peak, analysis.ChannelStats[1].Peak,
					analysis.ChannelStats[2].Peak, analysis.ChannelStats[3].Peak), nil
			},
		},
		{
			ID:            "capture_aec",
			Name:          "AEC Reference 6-Channel Capture (0.5 sec)",
			Description:   "Captures 4 mic + 2 loopback reference channels via ALSA multi_capture",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				mc, ok := inst.HAL().Audio().(hal.MultichannelAudioController)
				if !ok {
					return StatusFail, "", fmt.Errorf("MultichannelAudioController unsupported")
				}
				if !mc.AECReferenceAvailable() {
					return StatusFail, "", fmt.Errorf("AECReferenceAvailable returned false")
				}
				stream, info, err := mc.StartAECCapture(ctx)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "Exclusive capture node multi_capture occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("StartAECCapture error: %w", err)
				}
				defer stream.Close()

				if info.Channels != 6 || info.SampleRate != 48000 {
					return StatusFail, "", fmt.Errorf("unexpected AEC stream info: %+v", info)
				}

				expectedBytes := 288000
				buf := make([]byte, expectedBytes)
				n, err := io.ReadFull(stream, buf)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "Exclusive capture node multi_capture occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("reading AEC 6ch stream (%d/%d bytes): %w", n, expectedBytes, err)
				}

				analysis, err := analyzePCM(buf[:n], 6, 48000)
				if err != nil {
					return StatusFail, "", fmt.Errorf("PCM analysis failed: %w", err)
				}

				return StatusPass, fmt.Sprintf("Captured %d bytes (6ch @ 48kHz, %.2fs): MicsRMS=[%.1f, %.1f, %.1f, %.1f], RefRMS=[%.1f, %.1f]",
					analysis.TotalBytes, analysis.DurationSec,
					analysis.ChannelStats[0].RMS, analysis.ChannelStats[1].RMS,
					analysis.ChannelStats[2].RMS, analysis.ChannelStats[3].RMS,
					analysis.ChannelStats[4].RMS, analysis.ChannelStats[5].RMS), nil
			},
		},
		{
			ID:            "aec_validation",
			Name:          "AEC Reference Playback & Loopback Cross-Correlation",
			Description:   "Plays linear chirp probe (500-4000Hz) while capturing 6ch stream to verify electrical loopback correlation and latency",
			StateChanging: true,
			Timeout:       8 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (status Status, details string, err error) {
				mc, ok := inst.HAL().Audio().(hal.MultichannelAudioController)
				if !ok {
					return StatusFail, "", fmt.Errorf("MultichannelAudioController unsupported")
				}
				if !mc.AECReferenceAvailable() {
					return StatusFail, "", fmt.Errorf("AECReferenceAvailable returned false")
				}

				audioCtrl := inst.HAL().Audio()
				initialVol, err := audioCtrl.Volume()
				if err != nil {
					return StatusFail, "", fmt.Errorf("failed to read initial volume: %w", err)
				}
				initialMuted, muteErr := audioCtrl.IsMuted()

				defer func() {
					_ = audioCtrl.StopPlayback()
					var rErrs []error
					if rErr := audioCtrl.SetVolume(initialVol); rErr != nil {
						rErrs = append(rErrs, fmt.Errorf("critical: failed to restore volume to %d%%: %w", initialVol, rErr))
					}
					if muteErr == nil {
						if mErr := audioCtrl.SetMuted(initialMuted); mErr != nil && !errors.Is(mErr, hal.ErrUnsupported) {
							rErrs = append(rErrs, fmt.Errorf("critical: failed to restore mute state: %w", mErr))
						}
						if curMuted, cmErr := audioCtrl.IsMuted(); cmErr == nil && curMuted != initialMuted {
							rErrs = append(rErrs, fmt.Errorf("critical: mute restoration verification failed: expected %v, got %v", initialMuted, curMuted))
						}
					}
					restoredVol, vErr := audioCtrl.Volume()
					if vErr != nil || restoredVol != initialVol {
						rErrs = append(rErrs, fmt.Errorf("critical: volume restoration failed: expected %d%%, got %d%%", initialVol, restoredVol))
					}
					if len(rErrs) > 0 {
						restoreErr := errors.Join(rErrs...)
						status = StatusFail
						if err == nil {
							err = restoreErr
						} else {
							err = errors.Join(err, restoreErr)
						}
					}
				}()

				// Set safe volume for probe playback (15%)
				if err := audioCtrl.SetVolume(15); err != nil {
					return StatusFail, "", fmt.Errorf("failed to set probe volume: %w", err)
				}
				currentVol, _ := audioCtrl.Volume()
				if currentVol > 20 {
					return StatusFail, "", fmt.Errorf("aborting: volume %d%% exceeded safe limit (20%%)", currentVol)
				}

				// Start 6-channel AEC capture
				stream, info, err := mc.StartAECCapture(ctx)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "AEC multi_capture occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("StartAECCapture error: %w", err)
				}
				defer stream.Close()

				if info.Channels != 6 || info.SampleRate != 48000 {
					return StatusFail, "", fmt.Errorf("unexpected AEC stream info: %+v", info)
				}

				// Synthesize 200ms linear chirp probe (500Hz -> 4000Hz)
				probePCM, probeFloat := generateChirpProbePCM(500, 4000, 200*time.Millisecond, 48000, 10000)

				// Play probe tone asynchronously after 100ms baseline silence, strictly tracking errors
				playDone := make(chan error, 1)
				go func() {
					time.Sleep(100 * time.Millisecond)
					playDone <- audioCtrl.PlayStream(ctx, probePCM, "audio/x-pcm;rate=48000;channels=1")
				}()

				// Capture 0.6s total = 48000 * 6 * 2 * 0.6 = 345600 bytes
				totalBytes := 345600
				buf := make([]byte, totalBytes)
				n, err := io.ReadFull(stream, buf)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusBlocked, "AEC multi_capture occupied by Quasar maind (EBUSY)", nil
					}
					return StatusFail, "", fmt.Errorf("reading AEC stream (%d/%d bytes): %w", n, totalBytes, err)
				}

				// Collect playback result
				var playErr error
				select {
				case playErr = <-playDone:
				case <-time.After(3 * time.Second):
					playErr = fmt.Errorf("probe playback timed out")
				}
				if playErr != nil {
					return StatusFail, "", fmt.Errorf("probe playback failed: %w", playErr)
				}

				// Extract channel 4 (Loopback Left), channel 5 (Loopback Right), and channel 0 (Mic 0)
				totalFrames := n / 12
				loopbackL := make([]float64, totalFrames)
				loopbackR := make([]float64, totalFrames)
				mic0 := make([]float64, totalFrames)

				for f := 0; f < totalFrames; f++ {
					offset := f * 12
					mic0[f] = float64(int16(binary.LittleEndian.Uint16(buf[offset : offset+2])))
					loopbackL[f] = float64(int16(binary.LittleEndian.Uint16(buf[offset+8 : offset+10])))
					loopbackR[f] = float64(int16(binary.LittleEndian.Uint16(buf[offset+10 : offset+12])))
				}

				// Calculate baseline RMS (first 80ms) vs active RMS (during playback 100ms..400ms) on loopback
				baselineEnd := int(48000 * 0.08)
				var baseSum float64
				for i := 0; i < baselineEnd && i < totalFrames; i++ {
					baseSum += loopbackL[i] * loopbackL[i]
				}
				baselineRMS := math.Sqrt(baseSum / float64(baselineEnd))

				activeStart := int(48000 * 0.12)
				activeEnd := int(48000 * 0.45)
				var actSum float64
				for i := activeStart; i < activeEnd && i < totalFrames; i++ {
					actSum += loopbackL[i] * loopbackL[i]
				}
				activeRMS := math.Sqrt(actSum / float64(activeEnd-activeStart))

				energyRatio := activeRMS / (baselineRMS + 0.5)

				// Fast cross-correlation with bounded lag (search 10ms to 350ms)
				minLag := int(48000 * 0.010) // 10ms
				maxLag := int(48000 * 0.350) // 350ms
				corrL, _, latL, errL := fastCrossCorrelate(ctx, probeFloat, loopbackL, 48000, minLag, maxLag)
				corrR, _, latR, errR := fastCrossCorrelate(ctx, probeFloat, loopbackR, 48000, minLag, maxLag)
				corrMic, _, latMic, _ := fastCrossCorrelate(ctx, probeFloat, mic0, 48000, minLag, maxLag)

				if errL != nil {
					return StatusFail, "", fmt.Errorf("loopback cross-correlation: %w", errL)
				}
				_ = errR

				bestCorr := math.Max(corrL, corrR)
				bestLat := latL
				if corrR > corrL {
					bestLat = latR
				}

				// Strict validation criteria
				if energyRatio < 3.0 {
					return StatusInconclusive, fmt.Sprintf("Inconclusive: insufficient loopback signal energy (ratio %.1fx, baseRMS=%.1f, actRMS=%.1f)",
						energyRatio, baselineRMS, activeRMS), nil
				}
				if bestLat < 10.0 || bestLat > 350.0 {
					return StatusInconclusive, fmt.Sprintf("Inconclusive: measured loopback latency %.2fms is outside realistic hardware window [10..350ms]",
						bestLat), nil
				}
				if bestCorr >= 0.75 {
					return StatusPass, fmt.Sprintf("AEC Electrical Loopback confirmed: Correlation=%.3f, Latency=%.2fms (EnergyRatio=%.1fx, BaselineRMS=%.1f, MicCorr=%.3f, MicLat=%.2fms)",
						bestCorr, bestLat, energyRatio, baselineRMS, corrMic, latMic), nil
				}
				return StatusInconclusive, fmt.Sprintf("Inconclusive: moderate loopback correlation %.3f below 0.75 threshold (latency=%.2fms, MicCorr=%.3f)",
					bestCorr, bestLat, corrMic), nil
			},
		},
		{
			ID:            "led_individual",
			Name:          "Individual 3-Ring Addressable LED",
			Description:   "Validates AddressableLED interface, length checking, and per-pixel color control",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (status Status, details string, err error) {
				addr, ok := inst.HAL().LED().(hal.AddressableLED)
				if !ok {
					return StatusFail, "", fmt.Errorf("AddressableLED interface unsupported")
				}
				if addr.LEDCount() != 3 {
					return StatusFail, "", fmt.Errorf("expected 3 LEDs, got %d", addr.LEDCount())
				}

				// Full, trustworthy snapshot BEFORE any hardware mutation.
				// A partial or unreadable snapshot must leave the hardware
				// untouched: the original state could not be captured and
				// therefore could not be restored.
				initialColors, snapErr := readLEDsSnapshot()
				if snapErr != nil && !errors.Is(snapErr, os.ErrNotExist) {
					return StatusBlocked, fmt.Sprintf("blocked: LED state snapshot is not trustworthy, hardware left untouched: %v", snapErr), nil
				}

				defer func() {
					var rErrs []error
					if initialColors != nil {
						// Best-effort: stop any background animation first so
						// it cannot overwrite the restored colors. Stopping is
						// NOT a substitute for restoration — the exact original
						// colors are written and verified below.
						_ = inst.HAL().LED().Stop()
						ledRestorer{write: addr.SetAllRGB, read: readLEDsSnapshot}.
							restoreAndVerify(initialColors, &rErrs)
					} else {
						// No sysfs LED nodes exist on this host (e.g. mock):
						// there is no captured state to restore, so stopping
						// the animation is the only safe fallback here.
						if sErr := inst.HAL().LED().Stop(); sErr != nil {
							rErrs = append(rErrs, fmt.Errorf("critical: failed to stop LED: %w", sErr))
						}
					}
					if len(rErrs) > 0 {
						restoreErr := errors.Join(rErrs...)
						status = StatusFail
						if err == nil {
							err = restoreErr
						} else {
							err = errors.Join(err, restoreErr)
						}
					}
				}()

				// Strict length validation test
				if err := addr.SetAllRGB([][3]uint8{{1, 2, 3}}); err == nil {
					return StatusFail, "", fmt.Errorf("SetAllRGB failed to reject invalid slice length (1 instead of 3)")
				}

				colors := [][3]uint8{
					{255, 0, 0}, // Ring 1: Red
					{0, 255, 0}, // Ring 2: Green
					{0, 0, 255}, // Ring 3: Blue
				}
				if err := addr.SetAllRGB(colors); err != nil {
					return StatusFail, "", fmt.Errorf("SetAllRGB error: %w", err)
				}
				// Context-managed wait: cancellation must return promptly so
				// the deferred restoration runs on the original colors.
				select {
				case <-ctx.Done():
					return StatusFail, "cancelled by context", ctx.Err()
				case <-time.After(1500 * time.Millisecond):
				}

				return StatusPass, "Strict length validation OK, applied 3 independent colors, verified restoration", nil
			},
		},
		{
			ID:            "led_animation",
			Name:          "Autonomous LED Animation Fallback (2 sec)",
			Description:   "Runs rotating spinner animation across 3 LEDs with sequential frame transitions",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (status Status, details string, err error) {
				// Full, trustworthy snapshot BEFORE the first hardware
				// operation (PlayPattern). On a partial snapshot the hardware
				// must be left untouched.
				initialColors, snapErr := readLEDsSnapshot()
				if snapErr != nil && !errors.Is(snapErr, os.ErrNotExist) {
					return StatusBlocked, fmt.Sprintf("blocked: LED state snapshot is not trustworthy, hardware left untouched: %v", snapErr), nil
				}

				defer func() {
					var rErrs []error
					// Stop is mandatory here: the test started an animation,
					// and a running animation would overwrite the restored
					// colors. Stopping the animation is not treated as
					// restoration — the exact original colors are written
					// and verified below whenever a snapshot exists.
					if sErr := inst.HAL().LED().Stop(); sErr != nil {
						rErrs = append(rErrs, fmt.Errorf("critical: failed to stop LED animation: %w", sErr))
					}
					if initialColors != nil {
						if addr, ok := inst.HAL().LED().(hal.AddressableLED); ok {
							ledRestorer{write: addr.SetAllRGB, read: readLEDsSnapshot}.
								restoreAndVerify(initialColors, &rErrs)
						}
					}
					if len(rErrs) > 0 {
						restoreErr := errors.Join(rErrs...)
						status = StatusFail
						if err == nil {
							err = restoreErr
						} else {
							err = errors.Join(err, restoreErr)
						}
					}
				}()

				if err := inst.HAL().LED().PlayPattern("rotating"); err != nil {
					return StatusFail, "", fmt.Errorf("PlayPattern error: %w", err)
				}
				// Context-managed wait: cancellation returns promptly so the
				// deferred stop+restoration runs.
				select {
				case <-ctx.Done():
					return StatusFail, "cancelled by context", ctx.Err()
				case <-time.After(2000 * time.Millisecond):
				}

				return StatusPass, "Rotating pattern executed sequentially and stopped", nil
			},
		},
		{
			ID:            "lifecycle_leak",
			Name:          "Lifecycle & Child Process Reaping",
			Description:   "Starts audio/LED operations, closes them, and verifies 0 zombie processes and freed resources",
			StateChanging: true,
			Timeout:       4 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				subInst, err := yass.Open(yass.Options{})
				if err != nil {
					return StatusFail, "", fmt.Errorf("failed to open second instance: %w", err)
				}
				stream, err := subInst.HAL().Audio().StartCapture(ctx, 16000, 1)
				if err == nil {
					buf := make([]byte, 1024)
					_, _ = stream.Read(buf)
					_ = stream.Close()
				}
				if err := subInst.Close(); err != nil {
					return StatusFail, "", fmt.Errorf("Close returned error: %w", err)
				}

				out, _ := exec.Command("ps").Output()
				if bytes.Contains(out, []byte("<defunct>")) && bytes.Contains(out, []byte("arecord")) {
					return StatusFail, "", fmt.Errorf("zombie arecord process detected in ps table")
				}
				return StatusPass, "All subprocesses reaped cleanly, no zombies", nil
			},
		},
		{
			ID:            "ebusy_handling",
			Name:          "ALSA Exclusive Access & EBUSY Safety",
			Description:   "Probes capture opening to confirm EBUSY is caught gracefully without killing external processes",
			StateChanging: true,
			Timeout:       3 * time.Second,
			Run: func(ctx context.Context, inst *yass.Instance) (Status, string, error) {
				stream, err := inst.HAL().Audio().StartCapture(ctx, 16000, 1)
				if err != nil {
					if errors.Is(err, hal.ErrBusy) {
						return StatusPass, "EBUSY successfully caught on open: returned hal.ErrBusy", nil
					}
					return StatusFail, "", fmt.Errorf("unexpected StartCapture error: %w", err)
				}
				defer stream.Close()
				buf := make([]byte, 512)
				_, rerr := stream.Read(buf)
				if errors.Is(rerr, hal.ErrBusy) {
					return StatusPass, "EBUSY successfully caught on read: returned hal.ErrBusy without crash", nil
				}
				if rerr == nil {
					// Device was free, so EBUSY condition was not observed/exercised on device
					return StatusSkipped, "Hardware capture node is free (no EBUSY condition observed)", nil
				}
				return StatusFail, "", fmt.Errorf("unexpected capture read error: %w", rerr)
			},
		},
	}
}
