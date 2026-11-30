package mango

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/OpenYAS/yass/internal/drivers/internal/common"
	"github.com/OpenYAS/yass/pkg/hal"
)

const (
	defaultPowerSupplyRoot = "/sys/class/power_supply"
	defaultCoulombRoot     = "/sys/devices/virtual/cw2217_cls/cw2217_coulomb"
	defaultChargerRoot     = "/sys/devices/virtual/ip2366_cls/ip2366_charger"
)

type system struct{ *common.System }

func (s *system) Stats() (hal.SystemStats, error) {
	stats, err := s.System.Stats()
	if err == nil {
		stats.Battery = readBatteryPaths(defaultPowerSupplyRoot, defaultCoulombRoot, defaultChargerRoot)
	}
	return stats, err
}

func readBatteryPaths(powerSupplyRoot, coulombRoot, chargerRoot string) *hal.BatteryStats {
	if stats := readPowerSupplyBattery(powerSupplyRoot); stats != nil {
		return stats
	}
	return readVendorBattery(coulombRoot, chargerRoot)
}

func readPowerSupplyBattery(root string) *hal.BatteryStats {
	if root == "" {
		return nil
	}
	nodes, err := os.ReadDir(root)
	if err != nil {
		return nil
	}

	var battery string
	for _, node := range nodes {
		dir := filepath.Join(root, node.Name())
		kind, err := readAttribute(dir, "type")
		if err != nil || kind != "Battery" {
			continue
		}
		present, err := readAttribute(dir, "present")
		if (err == nil && present != "1") || (err != nil && !errors.Is(err, os.ErrNotExist)) {
			continue
		}
		if battery != "" {
			return nil // no evidence about which battery powers the station
		}
		battery = dir
	}
	if battery == "" {
		return nil
	}

	var stats hal.BatteryStats
	if capacity, err := readAttribute(battery, "capacity"); err == nil {
		if value, err := strconv.Atoi(capacity); err == nil && value >= 0 && value <= 100 {
			stats.CapacityPercent = &value
		}
	}
	if status, err := readAttribute(battery, "status"); err == nil {
		stats.Status = normalizeBatteryStatus(status)
	}
	if cycles, err := readIntRange(battery, "cycle_count", 0, 100000); err == nil {
		stats.CycleCount = &cycles
	}
	if stats.CapacityPercent == nil && stats.Status == "" && stats.CycleCount == nil {
		return nil
	}
	return &stats
}

// readVendorBattery reads the vendor cw2217 fuel-gauge and ip2366 charger
// virtual sysfs classes confirmed in Station Street firmware (maind / battery_led_util):
//   - /sys/devices/virtual/cw2217_cls/cw2217_coulomb/{capacity,soh,cycle}
//   - /sys/devices/virtual/ip2366_cls/ip2366_charger/{charge_status,is_pd,pd_protocol}
func readVendorBattery(coulombRoot, chargerRoot string) *hal.BatteryStats {
	var stats hal.BatteryStats
	if coulombRoot != "" {
		if value, err := readIntRange(coulombRoot, "capacity", 0, 100); err == nil {
			stats.CapacityPercent = &value
		}
		if soh, err := readIntRange(coulombRoot, "soh", 0, 100); err == nil {
			stats.HealthPercent = &soh
		}
		if cycles, err := readIntRange(coulombRoot, "cycle", 0, 100000); err == nil {
			stats.CycleCount = &cycles
		}
	}
	if chargerRoot != "" {
		if status, err := readAttribute(chargerRoot, "charge_status"); err == nil {
			stats.Status = normalizeBatteryStatus(status)
		}
		if rawPD, err := readAttribute(chargerRoot, "is_pd"); err == nil {
			if isPD, ok := parseSysfsBool(rawPD); ok {
				stats.IsPD = &isPD
			}
		}
		if proto, err := readAttribute(chargerRoot, "pd_protocol"); err == nil {
			if clean := sanitizeProtocol(proto); clean != "" {
				stats.PDProtocol = clean
			}
		}
	}
	if stats.CapacityPercent == nil && stats.Status == "" && stats.HealthPercent == nil &&
		stats.CycleCount == nil && stats.IsPD == nil && stats.PDProtocol == "" {
		return nil
	}
	return &stats
}

func readIntRange(dir, attr string, minVal, maxVal int) (int, error) {
	raw, err := readAttribute(dir, attr)
	if err != nil {
		return 0, err
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, strconv.ErrRange
	}
	return v, nil
}

func parseSysfsBool(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true, true
	case "0", "false", "no":
		return false, true
	default:
		return false, false
	}
}

func sanitizeProtocol(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 32 || strings.EqualFold(s, "none") || strings.EqualFold(s, "unknown") {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return ""
		}
	}
	return s
}

func normalizeBatteryStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "charging":
		return "Charging"
	case "discharging":
		return "Discharging"
	case "not charging", "not_charging":
		return "Not charging"
	case "full":
		return "Full"
	default:
		return ""
	}
}

func readAttribute(node, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(node, name))
	return strings.TrimSpace(string(data)), err
}
