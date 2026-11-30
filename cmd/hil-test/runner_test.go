package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/OpenYAS/yass"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestPCMAnalysis_ExtremeValuesAndOverflow(t *testing.T) {
	// Test the specific extreme values required by audit: 0, 1, -1, 32767, -32768
	samples := []int16{0, 1, -1, 32767, -32768}
	pcm := make([]byte, len(samples)*2)
	for i, s := range samples {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}

	analysis, err := analyzePCM(pcm, 1, 16000)
	if err != nil {
		t.Fatalf("analyzePCM failed: %v", err)
	}

	st := analysis.ChannelStats[0]
	// -32768 must have absolute peak of 32768 without integer overflow!
	if st.Peak != 32768 {
		t.Fatalf("expected peak 32768 for -32768 sample, got %d", st.Peak)
	}
	if !st.Clipped {
		t.Fatal("expected clipped to be true")
	}
	if st.ClippedCount != 2 { // 32767 and -32768
		t.Fatalf("expected clipped count 2, got %d", st.ClippedCount)
	}
}

func TestPCMAnalysis_SuspiciousSilenceAndDC(t *testing.T) {
	// 1. Completely zero PCM
	zeroPCM := make([]byte, 100*2)
	analysisZero, err := analyzePCM(zeroPCM, 1, 16000)
	if err != nil {
		t.Fatal(err)
	}
	if !analysisZero.SuspiciouslySilent {
		t.Fatal("expected SuspiciouslySilent to be true for all-zero PCM")
	}
	if analysisZero.ChannelStats[0].RMS != 0 {
		t.Fatalf("expected 0 RMS, got %v", analysisZero.ChannelStats[0].RMS)
	}
	if analysisZero.ChannelStats[0].ZeroSampleRatio != 1.0 {
		t.Fatalf("expected 1.0 zero ratio, got %v", analysisZero.ChannelStats[0].ZeroSampleRatio)
	}

	// 2. Normal quiet signal with DC offset
	dcPCM := make([]byte, 100*2)
	for i := 0; i < 100; i++ {
		// constant DC offset of 50
		binary.LittleEndian.PutUint16(dcPCM[i*2:], uint16(50))
	}
	analysisDC, err := analyzePCM(dcPCM, 1, 16000)
	if err != nil {
		t.Fatal(err)
	}
	if analysisDC.SuspiciouslySilent {
		t.Fatal("expected SuspiciouslySilent to be false when DC=50")
	}
	if math.Abs(analysisDC.ChannelStats[0].DCOffset-50.0) > 0.001 {
		t.Fatalf("expected DC offset 50.0, got %v", analysisDC.ChannelStats[0].DCOffset)
	}
	if analysisDC.ChannelStats[0].ZeroSampleRatio != 0.0 {
		t.Fatalf("expected 0.0 zero ratio, got %v", analysisDC.ChannelStats[0].ZeroSampleRatio)
	}
}

func TestFastCrossCorrelate_Delays(t *testing.T) {
	sampleRate := 48000
	totalLen := 28800 // 600ms

	// Generate chirp probe (500Hz -> 4000Hz, 200ms)
	_, probeFloat := generateChirpProbePCM(500, 4000, 200*time.Millisecond, sampleRate, 10000)
	probeLen := len(probeFloat)

	testCases := []struct {
		name       string
		delayMs    float64
		addNoise   bool
		attenuate  float64
		multiPeaks bool
	}{
		{"Delay_0ms", 0, false, 1.0, false},
		{"Delay_20ms", 20.0, false, 1.0, false},
		{"Delay_100ms", 100.0, false, 1.0, false},
		{"Delay_100ms_WithNoise", 100.0, true, 1.0, false},
		{"Delay_20ms_WeakSignal", 20.0, false, 0.01, false},
		{"Delay_20ms_CompetingPeaks", 20.0, false, 1.0, true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			delaySamples := int(tc.delayMs * float64(sampleRate) / 1000.0)
			signal := make([]float64, totalLen)

			// Place primary probe at delaySamples
			for i := 0; i < probeLen && delaySamples+i < totalLen; i++ {
				signal[delaySamples+i] = probeFloat[i] * tc.attenuate
			}

			if tc.multiPeaks {
				// Add secondary smaller competing peak at 150ms
				competingDelay := int(150.0 * float64(sampleRate) / 1000.0)
				for i := 0; i < probeLen && competingDelay+i < totalLen; i++ {
					signal[competingDelay+i] += probeFloat[i] * 0.4
				}
			}

			if tc.addNoise {
				r := rand.New(rand.NewSource(42))
				for i := range signal {
					signal[i] += (r.Float64()*2 - 1) * 3000
				}
			}

			maxCorr, bestLag, latencyMs, err := fastCrossCorrelate(context.Background(), probeFloat, signal, sampleRate, 0, 15000)
			if err != nil {
				t.Fatalf("fastCrossCorrelate failed: %v", err)
			}

			if math.Abs(float64(bestLag-delaySamples)) > 2 {
				t.Fatalf("expected best lag %d, got %d (diff=%d)", delaySamples, bestLag, bestLag-delaySamples)
			}
			if math.Abs(latencyMs-tc.delayMs) > 0.1 {
				t.Fatalf("expected latency %.2fms, got %.2fms", tc.delayMs, latencyMs)
			}
			minExpectedCorr := 0.90
			if tc.addNoise {
				minExpectedCorr = 0.80
			}
			if maxCorr < minExpectedCorr {
				t.Fatalf("expected correlation >= %.2f, got %.4f", minExpectedCorr, maxCorr)
			}
		})
	}
}

func TestFastCrossCorrelate_ZeroSignal(t *testing.T) {
	sampleRate := 48000
	_, probeFloat := generateChirpProbePCM(500, 4000, 100*time.Millisecond, sampleRate, 10000)
	zeroSignal := make([]float64, 9600)

	corr, lag, lat, err := fastCrossCorrelate(context.Background(), probeFloat, zeroSignal, sampleRate, 0, 4000)
	if err != nil {
		t.Fatalf("expected nil error on zero signal, got %v", err)
	}
	if corr != 0.0 || lag != 0 || lat != 0.0 {
		t.Fatalf("expected 0.0 correlation on zero signal, got corr=%v, lag=%v, lat=%v", corr, lag, lat)
	}
}

func TestFastCrossCorrelate_ContextCancellation(t *testing.T) {
	sampleRate := 48000
	_, probeFloat := generateChirpProbePCM(500, 4000, 100*time.Millisecond, sampleRate, 10000)
	signal := make([]float64, 48000)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, _, _, err := fastCrossCorrelate(ctx, probeFloat, signal, sampleRate, 0, 10000)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func BenchmarkFastCrossCorrelate(b *testing.B) {
	sampleRate := 48000
	totalLen := 28800 // 600ms signal @ 48kHz
	_, probeFloat := generateChirpProbePCM(500, 4000, 200*time.Millisecond, sampleRate, 10000)

	signal := make([]float64, totalLen)
	delay := int(134.0 * float64(sampleRate) / 1000.0)
	for i := 0; i < len(probeFloat) && delay+i < totalLen; i++ {
		signal[delay+i] = probeFloat[i]
	}

	minLag := int(float64(sampleRate) * 0.010) // 10ms
	maxLag := int(float64(sampleRate) * 0.350) // 350ms

	b.ResetTimer()
	b.ReportAllocs()

	ctx := context.Background()
	for i := 0; i < b.N; i++ {
		_, _, _, err := fastCrossCorrelate(ctx, probeFloat, signal, sampleRate, minLag, maxLag)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestHILRunner_JSONOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runHIL([]string{"-list"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected code 0 for -list, got %d", code)
	}

	stdout.Reset()
	stderr.Reset()
	_ = runHIL([]string{"-readonly", "-json"}, &stdout, &stderr)

	var report HILReport
	err := json.Unmarshal(stdout.Bytes(), &report)
	if err != nil {
		t.Fatalf("stdout did not contain valid JSON: %v\nOutput was: %s", err, stdout.String())
	}
	if report.Summary.Total == 0 {
		t.Fatal("expected non-zero total scenarios in report")
	}

	// Verify duration_ms is an integer and not nanoseconds (e.g. <= 10000)
	for _, res := range report.Results {
		if res.DurationMS > 100000 {
			t.Fatalf("duration_ms %d appears to be in nanoseconds instead of milliseconds!", res.DurationMS)
		}
	}
}

func TestHILRunner_ExitCodePolicies(t *testing.T) {
	// 1. Unknown scenario -> exit 1
	var out, errOut bytes.Buffer
	code := runHIL([]string{"-scenario=nonexistent"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("expected exit code 1 for unknown scenario, got %d", code)
	}

	// 2. Readonly scenarios that pass in mock -> exit 0
	out.Reset()
	errOut.Reset()
	code = runHIL([]string{"-mock", "-scenario=detect"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("expected exit code 0 for passing scenario in mock, got %d (stderr: %s)", code, errOut.String())
	}

	// 3. State changing scenario without --allow-hardware-changes -> SKIPPED (exit 4 when only skipped)
	out.Reset()
	errOut.Reset()
	code = runHIL([]string{"-mock", "-scenario=playback"}, &out, &errOut)
	if code != 4 {
		t.Fatalf("expected exit code 4 for skipped scenario, got %d", code)
	}

	// 4. Mixed result (Passed > 0, Skipped > 0) without --allow-hardware-changes -> exit 4
	out.Reset()
	errOut.Reset()
	code = runHIL([]string{"-mock", "-scenario=all"}, &out, &errOut)
	if code != 4 {
		t.Fatalf("expected exit code 4 for mixed passed/skipped result, got %d", code)
	}

	// 5. Explicit -readonly mode with only read-only tests -> exit 0
	out.Reset()
	errOut.Reset()
	code = runHIL([]string{"-mock", "-readonly"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("expected exit code 0 for -readonly mode, got %d", code)
	}
}

func TestHILScenarios_MockExecution(t *testing.T) {
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatalf("failed to open mock instance: %v", err)
	}
	defer inst.Close()

	scenarios := getScenarios()
	for _, sc := range scenarios {
		if sc.ID == "detect" || sc.ID == "lifecycle_leak" || sc.ID == "capture_mono" ||
			sc.ID == "capture_multi" || sc.ID == "capture_aec" || sc.ID == "aec_validation" {
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		status, details, runErr := sc.Run(ctx, inst)
		cancel()

		if sc.ID == "alsa_check" || sc.ID == "playback" || sc.ID == "led_individual" || sc.ID == "led_animation" {
			if runErr != nil || status != StatusPass {
				t.Fatalf("scenario %s failed in mock: status=%s, details=%s, err=%v", sc.ID, status, details, runErr)
			}
		}
	}
}

func TestAECValidation_PlaybackErrorHandling(t *testing.T) {
	// Verify that if PlayStream fails, aec_validation fails and does not return PASS or hang
	var sc Scenario
	for _, s := range getScenarios() {
		if s.ID == "aec_validation" {
			sc = s
			break
		}
	}
	if sc.ID == "" {
		t.Fatal("aec_validation scenario not found")
	}

	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()

	// 1. In default OpenMock, capture stream returns EOF -> verify it does not return StatusPass.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	status, details, _ := sc.Run(ctx, inst)
	cancel()
	if status == StatusPass {
		t.Fatalf("expected non-PASS for mock aec_validation without stream, got PASS: %s", details)
	}

	// 2. Real PlayStream error path test: provide full 345600-byte 6-channel stream so ReadFull succeeds,
	// and set an explicit PlayStream error to verify that aec_validation catches it.
	mockAudio, ok := inst.HAL().Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", inst.HAL().Audio())
	}

	dummyAEC := make([]byte, 345600)
	mockAudio.SetAECCaptureReader(io.NopCloser(bytes.NewReader(dummyAEC)))
	playErrSentinel := errors.New("aplay process spawn failed")
	mockAudio.SetPlayStreamError(playErrSentinel)

	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()

	status2, details2, runErr2 := sc.Run(ctx2, inst)
	if status2 != StatusFail {
		t.Fatalf("expected StatusFail on PlayStream error, got %s (details: %s)", status2, details2)
	}
	if runErr2 == nil || !strings.Contains(runErr2.Error(), "probe playback failed: aplay process spawn failed") {
		t.Fatalf("expected playback error in runErr, got: %v", runErr2)
	}

	// Verify volume was restored to default 50%
	vol, _ := mockAudio.Volume()
	if vol != 50 {
		t.Fatalf("expected volume to be restored to 50%%, got %d%%", vol)
	}
}

func TestPlayback_RestorationFailureInDefer(t *testing.T) {
	var sc Scenario
	for _, s := range getScenarios() {
		if s.ID == "playback" {
			sc = s
			break
		}
	}
	if sc.ID == "" {
		t.Fatal("playback scenario not found")
	}

	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()

	mockAudio, ok := inst.HAL().Audio().(*hal.MockAudioController)
	if !ok {
		t.Fatalf("expected *hal.MockAudioController, got %T", inst.HAL().Audio())
	}

	// SetFailSetVolumeAfter(1, ...) allows the first SetVolume(15) in Step 3 to succeed,
	// but causes the deferred SetVolume(initialVol) to fail.
	mockAudio.SetFailSetVolumeAfter(1, errors.New("i2c bus error restoring volume"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	status, details, runErr := sc.Run(ctx, inst)

	if status != StatusFail {
		t.Fatalf("expected StatusFail when volume restoration fails in defer, got: %s (details: %s)", status, details)
	}
	if runErr == nil || !strings.Contains(runErr.Error(), "critical: failed to restore volume") {
		t.Fatalf("expected restoration failure error in runErr, got: %v", runErr)
	}
}
