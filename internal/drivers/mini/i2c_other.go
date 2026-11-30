//go:build !linux

package mini

import "github.com/OpenYAS/yass/pkg/hal"

func writeI2CReg(string, uint8, byte, []byte) error {
	return hal.ErrUnsupported
}
