//go:build linux

package mini

import (
	"fmt"
	"os"
	"syscall"
)

const i2cSlaveIoctl = 0x0703

func writeI2CReg(devPath string, addr uint8, reg byte, data []byte) error {
	f, err := os.OpenFile(devPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, i2cSlaveIoctl, uintptr(addr))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}

	payload := make([]byte, 1+len(data))
	payload[0] = reg
	copy(payload[1:], data)
	n, err := f.Write(payload)
	if err != nil {
		return err
	}
	if n != len(payload) {
		return fmt.Errorf("short i2c write to 0x%02x reg 0x%02x: %d/%d", addr, reg, n, len(payload))
	}
	return nil
}
