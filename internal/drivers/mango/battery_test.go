package mango

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadBattery(t *testing.T) {
	root := t.TempDir()
	write := func(name string, attributes map[string]string) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for attribute, value := range attributes {
			if err := os.WriteFile(filepath.Join(dir, attribute), []byte(value+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("ac", map[string]string{"type": "Mains", "status": "Charging"})
	write("unused", map[string]string{"type": "Battery", "present": "0", "capacity": "99"})
	if stats := readBatteryPaths(root, "", ""); stats != nil {
		t.Fatalf("unavailable battery: %+v", stats)
	}
	write("internal", map[string]string{"type": "Battery", "capacity": "0", "status": "Discharging"})
	if stats := readBatteryPaths(root, "", ""); stats == nil || stats.Status != "Discharging" ||
		stats.CapacityPercent == nil || *stats.CapacityPercent != 0 {
		t.Fatalf("empty battery: %+v", stats)
	}
	write("internal", map[string]string{"present": "1", "capacity": "101", "status": "Charging"})
	if stats := readBatteryPaths(root, "", ""); stats == nil || stats.Status != "Charging" || stats.CapacityPercent != nil {
		t.Fatalf("partial battery telemetry: %+v", stats)
	}
	write("external", map[string]string{"type": "Battery", "capacity": "45"})
	if stats := readBatteryPaths(root, "", ""); stats != nil {
		t.Fatalf("ambiguous battery choice: %+v", stats)
	}
}

func TestReadVendorBatteryPaths(t *testing.T) {
	base := t.TempDir()
	coulomb := filepath.Join(base, "cw2217_coulomb")
	charger := filepath.Join(base, "ip2366_charger")
	if err := os.MkdirAll(coulomb, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(charger, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coulomb, "capacity"), []byte("78\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coulomb, "soh"), []byte("96\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coulomb, "cycle"), []byte("14\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(charger, "charge_status"), []byte("charging\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(charger, "is_pd"), []byte("1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(charger, "pd_protocol"), []byte("PD3.0\n"), 0600); err != nil {
		t.Fatal(err)
	}

	stats := readBatteryPaths(filepath.Join(base, "missing-power-supply"), coulomb, charger)
	if stats == nil || stats.CapacityPercent == nil || *stats.CapacityPercent != 78 || stats.Status != "Charging" ||
		stats.HealthPercent == nil || *stats.HealthPercent != 96 ||
		stats.CycleCount == nil || *stats.CycleCount != 14 ||
		stats.IsPD == nil || !*stats.IsPD || stats.PDProtocol != "PD3.0" {
		t.Fatalf("expected vendor cw2217/ip2366 telemetry, got %+v", stats)
	}

	// Unknown status string or out-of-range percentage must be ignored without inventing values.
	if err := os.WriteFile(filepath.Join(charger, "charge_status"), []byte("3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(charger, "is_pd"), []byte("invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(charger, "pd_protocol"), []byte("none\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coulomb, "capacity"), []byte("105\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coulomb, "soh"), []byte("-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coulomb, "cycle"), []byte("-5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if stats := readBatteryPaths("", coulomb, charger); stats != nil {
		t.Fatalf("expected out-of-range/unknown vendor telemetry to be rejected, got %+v", stats)
	}
}
