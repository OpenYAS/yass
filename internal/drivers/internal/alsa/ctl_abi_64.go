//go:build linux && (arm64 || amd64 || riscv64 || loong64 || ppc64 || ppc64le || mips64 || mips64le || s390x)

package alsa

import (
	"encoding/binary"
	"syscall"
)

type cLong = int64
type cULong = uint64

const (
	ctlElemValBytes = 128 * 8 // 1024 bytes: union { long value[128]; ... }
	ctlElemValPad   = 4       // align union to 8 bytes after 4-byte bitfield on 64-bit
)

func putCLong(b []byte, v int64) {
	binary.LittleEndian.PutUint64(b[:8], uint64(v))
}

func getCLong(b []byte) int64 {
	return int64(binary.LittleEndian.Uint64(b[:8]))
}

type sndPCMSWParams struct {
	TStampMode       int32
	PeriodStep       uint32
	SleepMin         uint32
	_                uint32 // 64-bit alignment for snd_pcm_uframes_t
	AvailMin         uint64
	XferAlign        uint64
	StartThreshold   uint64
	StopThreshold    uint64
	SilenceThreshold uint64
	SilenceSize      uint64
	Boundary         uint64
	Proto            uint32
	TStampType       uint32
	Reserved         [56]byte
}

func ppollSyscall(fds uintptr, nfds uintptr, ts *syscall.Timespec) (uintptr, syscall.Errno) {
	r, _, e := syscall.Syscall6(syscall.SYS_PPOLL, fds, nfds, uintptr(unsafePointer(ts)), 0, 0, 0)
	return r, e
}
