//go:build linux && arm

package alsa

import (
	"encoding/binary"
	"syscall"
)

type cLong = int32
type cULong = uint32

const (
	ctlElemValBytes = 128 * 4 // 512 bytes: union { long value[128]; long long value[64]; }
	ctlElemValPad   = 4       // ARM EABI aligns 64-bit union members (integer64) to 8 bytes
)

func putCLong(b []byte, v int64) {
	binary.LittleEndian.PutUint32(b[:4], uint32(int32(v)))
}

func getCLong(b []byte) int64 {
	return int64(int32(binary.LittleEndian.Uint32(b[:4])))
}

type sndPCMSWParams struct {
	TStampMode       int32
	PeriodStep       uint32
	SleepMin         uint32
	AvailMin         uint32
	XferAlign        uint32
	StartThreshold   uint32
	StopThreshold    uint32
	SilenceThreshold uint32
	SilenceSize      uint32
	Boundary         uint32
	Proto            uint32
	TStampType       uint32
	Reserved         [56]byte
}

func ppollSyscall(fds uintptr, nfds uintptr, ts *syscall.Timespec) (uintptr, syscall.Errno) {
	r, _, e := syscall.Syscall6(syscall.SYS_PPOLL, fds, nfds, uintptr(unsafePointer(ts)), 0, 0, 0)
	return r, e
}
