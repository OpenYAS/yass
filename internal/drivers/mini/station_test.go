package mini

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
)

func testOptions() platform.Options {
	return platform.Options{Logger: log.New(io.Discard, "", 0)}
}

func TestLedRing_SysfsDriver(t *testing.T) {
	written := make(map[string]string)
	l := &ledRing{
		writeNode: func(node, val string) error {
			written[node] = val
			return nil
		},
	}
	if !l.hasSysfs() {
		t.Fatal("expected hasSysfs to be true")
	}

	if err := l.SetRGB(100, 50, 255); err != nil {
		t.Fatalf("SetRGB error: %v", err)
	}
	if written["mini2:red:ring1"] != "100" {
		t.Fatalf("mini2 ring1 red mismatch: %s", written["mini2:red:ring1"])
	}
	if err := l.SetState("listening"); err != nil {
		t.Fatalf("SetState error: %v", err)
	}
	if written["mini2:red:ring6"] != "100" {
		t.Fatalf("mini2 ring6 red mismatch: %s", written["mini2:red:ring6"])
	}
}

func TestStation_Profile(t *testing.T) {
	st, err := New(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	st.(*station).led.sysfsRoot = t.TempDir()
	defer func() { _ = st.Close() }()

	caps := st.Capabilities().Normalize()
	if caps.Model != "station-mini" || !caps.Has(capability.FeatureLEDRing) {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	// Mini capabilities must not claim input: the button matrix is not
	// reverse-engineered yet.
	if caps.Has(capability.FeatureInputBtns) {
		t.Fatal("input must not be claimed")
	}
	if err := st.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSysfsErrorsAndUnusedStop(t *testing.T) {
	sentinel := errors.New("write failed")
	calls := 0
	l := &ledRing{writeNode: func(string, string) error { calls++; return sentinel }}
	if err := l.Stop(); err != nil || calls != 0 {
		t.Fatalf("unused Stop: calls=%d err=%v", calls, err)
	}
	if err := l.SetRGB(1, 2, 3); !errors.Is(err, sentinel) {
		t.Fatalf("SetRGB hid error: %v", err)
	}
	if err := l.SetState("muted"); !errors.Is(err, sentinel) {
		t.Fatalf("SetState hid error: %v", err)
	}
	if err := l.Stop(); !errors.Is(err, sentinel) {
		t.Fatalf("Stop hid error: %v", err)
	}
}

func TestMini1I2C_IS31FL3236SequenceAndGate(t *testing.T) {
	type regWrite struct {
		addr uint8
		reg  byte
		data []byte
	}
	var writes []regWrite
	l := &ledRing{
		lg: log.New(io.Discard, "", 0),
		writeI2C: func(addr uint8, reg byte, data []byte) error {
			writes = append(writes, regWrite{addr: addr, reg: reg, data: append([]byte(nil), data...)})
			return nil
		},
	}
	if !l.RGBAvailable() {
		t.Fatal("expected Mini 1 I2C ring available when writeI2C hook is set")
	}
	if err := l.SetRGB(10, 20, 30); err != nil {
		t.Fatalf("SetRGB: %v", err)
	}
	// Init (0x00, 0x26, 0x4b) + PWM (0x01) + Update (0x25) = 5 writes.
	if len(writes) != 5 {
		t.Fatalf("expected 5 I2C writes on first SetRGB, got %d", len(writes))
	}
	if writes[0].addr != 0x3c || writes[0].reg != 0x00 || len(writes[0].data) != 1 || writes[0].data[0] != 0x01 {
		t.Fatalf("unexpected enable write: %+v", writes[0])
	}
	if writes[1].reg != 0x26 || len(writes[1].data) != 18 || writes[1].data[0] != 0x03 || writes[1].data[17] != 0x03 {
		t.Fatalf("unexpected mode write: reg=0x%02x len=%d", writes[1].reg, len(writes[1].data))
	}
	if writes[2].reg != 0x4b || len(writes[2].data) != 1 || writes[2].data[0] != 0x01 {
		t.Fatalf("unexpected freq write: %+v", writes[2])
	}
	if writes[3].reg != 0x01 || len(writes[3].data) != 18 || writes[3].data[0] != 10 || writes[3].data[1] != 20 || writes[3].data[2] != 30 {
		t.Fatalf("unexpected PWM write: %+v", writes[3])
	}
	if writes[4].reg != 0x25 || len(writes[4].data) != 1 || writes[4].data[0] != 0xaa {
		t.Fatalf("unexpected latch write: %+v", writes[4])
	}

	// Second call skips init and writes only PWM + latch.
	if err := l.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if len(writes) != 7 || writes[5].reg != 0x01 || writes[5].data[0] != 0 || writes[6].reg != 0x25 {
		t.Fatalf("unexpected Stop I2C writes: %+v", writes[5:])
	}

	// Missing /dev/i2c-0 or non-Mini1 host must report unavailable cleanly.
	absent := &ledRing{
		lg:              log.New(io.Discard, "", 0),
		i2cPath:         t.TempDir() + "/missing-i2c",
		asoundCardsPath: t.TempDir() + "/missing-cards",
		dtRoot:          t.TempDir(),
	}
	if absent.RGBAvailable() {
		t.Fatal("expected absent I2C node to report RGBAvailable=false")
	}
}
