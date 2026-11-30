package platform

import (
	"context"

	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/device"
	"github.com/OpenYAS/yass/pkg/hal"
	"github.com/OpenYAS/yass/pkg/led"
)

// NewMockStation builds a Station backed by the in-memory mock HAL. It
// is used by the mock mode of the daemon and the library facade.
func NewMockStation() Station {
	mh := hal.NewMockStationHAL(device.ModelMock, device.PlatformGeneric, "YASS Mock Station")
	return &mockStation{
		StationHAL: mh,
		caps: (capability.Device{
			Model:    device.ModelMock,
			Platform: device.PlatformGeneric,
			Name:     "YASS Mock Station",
			Features: []string{
				capability.FeatureLEDRGB,
				capability.FeatureLEDRing,
				capability.FeatureLEDPatterns,
				capability.FeatureAudioVolume,
				capability.FeatureAudioMicGain,
				capability.FeatureAudioPlay,
				capability.FeatureAudioCap,
				capability.FeatureInputBtns,
				capability.FeatureDisplayText,
				capability.FeatureSystemStats,
			},
			Topology: capability.Topology{RingLEDs: 12},
		}).Normalize(),
	}
}

// mockStation adapts the public mock HAL to the internal Station
// contract.
type mockStation struct {
	hal.StationHAL
	caps capability.Device
}

func (m *mockStation) Capabilities() capability.Device { return m.caps }

// MockHAL returns the underlying mock HAL for tools and tests that need
// to inspect the recorded device state.
func (m *mockStation) MockHAL() hal.StationHAL { return m.StationHAL }

func (m *mockStation) LED() LEDSubsystem { return &mockLEDSubsystem{led: m.StationHAL.LED()} }

func (m *mockStation) Init(context.Context) error { return nil }

func (m *mockStation) Close() error { return m.StationHAL.Close() }

// mockLEDSubsystem bridges the mock HAL LED controller to the internal
// LEDSubsystem contract.
type mockLEDSubsystem struct {
	led hal.LedController
}

func (s *mockLEDSubsystem) SetRGB(r, g, b uint8) error { return s.led.SetRGB(r, g, b) }

func (s *mockLEDSubsystem) SetState(state led.NamedState) error {
	return s.led.SetState(string(state))
}

func (s *mockLEDSubsystem) PlayPattern(name string) error { return s.led.PlayPattern(name) }

func (s *mockLEDSubsystem) Stop() error { return s.led.Stop() }

func (s *mockLEDSubsystem) RGBAvailable() bool { return s.led.RGBAvailable() }

func (s *mockLEDSubsystem) PatternAvailable() bool { return s.led.PatternAvailable() }

func (s *mockLEDSubsystem) LEDCount() int {
	if a, ok := s.led.(hal.AddressableLED); ok {
		return a.LEDCount()
	}
	return 1
}

func (s *mockLEDSubsystem) SetPixelRGB(index int, r, g, b uint8) error {
	if a, ok := s.led.(hal.AddressableLED); ok {
		return a.SetPixelRGB(index, r, g, b)
	}
	return hal.ErrUnsupported
}

func (s *mockLEDSubsystem) SetAllRGB(colors [][3]uint8) error {
	if a, ok := s.led.(hal.AddressableLED); ok {
		return a.SetAllRGB(colors)
	}
	return hal.ErrUnsupported
}
