package pickle

import (
	"context"
	"io"
	"log"
	"testing"

	"github.com/OpenYAS/yass/internal/drivers/internal/alsa"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestStation_ProfileAndHonestCapabilities(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if st.ID() != "station-mini-3-pro" || st.Platform() != "pickle" || st.Name() != "Yandex Station Mini 3 Pro" {
		t.Fatalf("unexpected identity: %s / %s / %s", st.ID(), st.Platform(), st.Name())
	}

	caps := st.Capabilities().Normalize()
	for _, want := range []string{
		capability.FeatureAudioVolume,
		capability.FeatureAudioMute,
		capability.FeatureAudioPlay,
		capability.FeatureAudioCap,
		capability.FeatureSystemStats,
	} {
		if !caps.Has(want) {
			t.Fatalf("missing verified capability %q: %v", want, caps.Features)
		}
	}
	if fc, ok := st.Audio().(hal.AudioFormatsController); !ok || !fc.AudioFormats().HardwareMuteAvailable {
		t.Fatalf("expected AudioFormats.HardwareMuteAvailable on Mini 3 Pro")
	}
	for _, unverified := range []string{
		capability.FeatureLEDRing,
		capability.FeatureLEDRGB,
		capability.FeatureDisplayText,
		capability.FeatureInputBtns,
		capability.FeatureInputMicSw,
		capability.FeatureAudioRawCap,
		capability.FeatureAudioAEC,
	} {
		if caps.Has(unverified) {
			t.Fatalf("unverified capability %q must not be claimed yet", unverified)
		}
	}

	if st.Display().IsAvailable() {
		t.Fatal("display availability must be false")
	}
	if err := st.Display().SetText("12:34"); err != hal.ErrUnsupported {
		t.Fatalf("Display.SetText: got %v, want ErrUnsupported", err)
	}
	if st.LED().RGBAvailable() || st.LED().PatternAvailable() {
		t.Fatal("unverified LED must report unavailable")
	}
}

func TestStation_InvertedAmpMute(t *testing.T) {
	st, err := New(platform.Options{Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s := st.(*station)
	defer func() { _ = s.Close() }()

	var ssetArgs [][]string
	mutedState := false
	s.audio = alsa.New(alsa.Config{
		PlaybackDevice: "default",
		CaptureDevice:  "default",
		DefaultRate:    48000,
		DefaultCh:      2,
		MuteControl:    "speaker Acm8625 AMP mute status",
		MuteInverted:   true,
		MixerRunner: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "get" {
				if mutedState {
					return []byte("Mono: [on]"), nil
				}
				return []byte("Mono: [off]"), nil
			}
			if len(args) >= 3 && args[0] == "sset" {
				ssetArgs = append(ssetArgs, args)
				mutedState = args[2] == "on"
				return nil, nil
			}
			return nil, nil
		},
	}, log.New(io.Discard, "", 0))

	if err := s.audio.SetMuted(true); err != nil {
		t.Fatalf("SetMuted(true): %v", err)
	}
	muted, err := s.audio.IsMuted()
	if err != nil || !muted {
		t.Fatalf("expected muted=true, got %v err=%v", muted, err)
	}
	if len(ssetArgs) != 1 || ssetArgs[0][1] != "speaker Acm8625 AMP mute status" || ssetArgs[0][2] != "on" {
		t.Fatalf("unexpected sset args: %v", ssetArgs)
	}
}
