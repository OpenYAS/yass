package evdev

import (
	"io"
	"os"
	"syscall"
	"unsafe"

	"github.com/OpenYAS/yass/pkg/hal"
)

const (
	// EVIOCGKEY(sizeof(keys)) copies the current EV_KEY bitmap.
	getKeys = 0x80104518
	// EVIOCGSW(sizeof(switches)) copies the current EV_SW bitmap.
	getSwitches = 0x80084519
)

func readEvdevBitmap(reader io.ReadCloser, req uintptr, buf []byte) error {
	file, ok := reader.(*os.File)
	if !ok {
		return hal.ErrUnsupported
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	err = raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(&buf[0])))
	})
	if err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func readMuteKey(reader io.ReadCloser) (bool, error) {
	var keys [16]byte
	if err := readEvdevBitmap(reader, getKeys, keys[:]); err != nil {
		return false, err
	}
	return keys[keyMute/8]&(1<<(keyMute%8)) != 0, nil
}

func readMuteSwitch(reader io.ReadCloser) (bool, error) {
	var switches [8]byte
	if err := readEvdevBitmap(reader, getSwitches, switches[:]); err != nil {
		return false, err
	}
	return switches[swMute/8]&(1<<(swMute%8)) != 0, nil
}
