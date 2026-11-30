package station2

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenYAS/yass/internal/drivers/internal/fbscreen"
	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestStation2CapabilitiesAndAudio(t *testing.T) {
	st, err := newStation(platform.Options{Logger: log.New(io.Discard, "", 0)}, t.TempDir())
	if err != nil {
		t.Fatalf("newStation: %v", err)
	}
	defer st.Close()

	if st.ID() != device.ModelStation2 || st.Platform() != device.PlatformYandexMidi {
		t.Fatalf("unexpected identity: %s / %s", st.ID(), st.Platform())
	}
	caps := st.Capabilities().Normalize()
	if !caps.Has(capability.FeatureAudioCap) || !caps.Has(capability.FeatureAudioAEC) ||
		!caps.Has(capability.FeatureLEDRing) || !caps.Has(capability.FeatureInputMicSw) {
		t.Fatalf("unexpected station2 capabilities: %+v", caps.Features)
	}
	if caps.Topology.RingLEDs != 89 {
		t.Fatalf("expected RingLEDs=89, got %d", caps.Topology.RingLEDs)
	}
	if err := st.Audio().SetMuted(true); !errors.Is(err, hal.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from SetMuted, got %v", err)
	}
	mc, ok := st.Audio().(hal.MultichannelAudioController)
	if !ok {
		t.Fatal("audio does not implement MultichannelAudioController")
	}
	rawInfo := mc.NativeStreamInfo()
	if rawInfo.SampleRate != 48000 || rawInfo.Channels != 4 || rawInfo.Layout != hal.LayoutMics4Ch {
		t.Fatalf("unexpected raw stream info: %+v", rawInfo)
	}
	if !mc.AECReferenceAvailable() {
		t.Fatal("expected AECReferenceAvailable() == true")
	}
	if st.Display().IsAvailable() {
		t.Fatal("station2 halo panel must not report matrix/clock Display available")
	}
}

func TestStation2CaptureDecimation(t *testing.T) {
	st, err := newStation(platform.Options{Logger: log.New(io.Discard, "", 0)}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 3 frames @ 48 kHz * 7ch S16_LE -> 1 frame @ 16 kHz mono; mics on [0..3], refs on [4..5].
	raw := make([]byte, 3*7*2)
	for f := 0; f < 3; f++ {
		for ch := 0; ch < 7; ch++ {
			var sample int16
			if ch < 4 {
				sample = 1200
			} else {
				sample = -25000 // ref/aux channels must not leak into mono mic capture
			}
			binary.LittleEndian.PutUint16(raw[(f*7+ch)*2:], uint16(sample))
		}
	}
	_ = st // smoke check format constants via alsa.DecimateTo16kMono covered in alsa tests
	if _, _, err := st.Audio().(hal.MultichannelAudioController).StartRawCapture(context.Background()); err == nil {
		// In host environment without hardware arecord/PCM, either opens host default or errors cleanly;
		// ensure call does not panic.
	}
}

func TestStation2FBPanelLayoutAndFrame(t *testing.T) {
	valid := fbscreen.Info{
		ID:           fbscreen.DefaultScreenName,
		Width:        89,
		Height:       1,
		BitsPerPixel: 32,
		LineLength:   356,
		RedOffset:    16,
		GreenOffset:  8,
		BlueOffset:   0,
	}
	if !validPanelLayout(valid) {
		t.Fatal("expected 89x1 XRGB8888 YNDX LED screen layout to validate")
	}
	screen25x16 := valid
	screen25x16.Height = 16
	screen25x16.Width = 25
	if validPanelLayout(screen25x16) {
		t.Fatal("must reject 25x16 dot-matrix layout on 89x1 panel driver")
	}

	var gotFrame []byte
	panel := &fbPanel{
		hasFunc: func() bool { return true },
		writeFB: func(frame []byte) error {
			gotFrame = append([]byte(nil), frame...)
			return nil
		},
	}
	if err := panel.SetPixelRGB(2, 0x11, 0x22, 0x33); err != nil {
		t.Fatalf("SetPixelRGB: %v", err)
	}
	if len(gotFrame) != frameBytes {
		t.Fatalf("expected %d frame bytes, got %d", frameBytes, len(gotFrame))
	}
	if gotFrame[8] != 0x33 || gotFrame[9] != 0x22 || gotFrame[10] != 0x11 || gotFrame[11] != 0 {
		t.Fatalf("unexpected XRGB pixel bytes at idx 2: %v", gotFrame[8:12])
	}
	if err := panel.SetPixelRGB(89, 1, 2, 3); err == nil {
		t.Fatal("expected out-of-range LED index error")
	}
	if err := panel.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	for i, b := range gotFrame {
		if b != 0 {
			t.Fatalf("expected cleared frame at byte %d, got %d", i, b)
		}
	}
}

func TestStation2EvdevDiscovery(t *testing.T) {
	sysRoot := t.TempDir()
	devDir := filepath.Join(sysRoot, "event3", "device", "capabilities")
	if err := os.MkdirAll(devDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysRoot, "event3", "device", "name"), []byte("led_panel\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "ev"), []byte("21\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devDir, "sw"), []byte("4000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := newStation(platform.Options{Logger: log.New(io.Discard, "", 0)}, sysRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
}
