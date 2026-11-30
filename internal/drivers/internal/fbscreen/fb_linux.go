//go:build linux

package fbscreen

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

const (
	fbiogetVScreenInfo = 0x4600
	fbiogetFScreenInfo = 0x4602
	fbioBlank          = 0x4611
	fbBlankUnblank     = 0
)

type fbBitfield struct {
	Offset   uint32
	Length   uint32
	MSBRight uint32
}

type fbVarScreenInfo struct {
	XRes         uint32
	YRes         uint32
	XResVirtual  uint32
	YResVirtual  uint32
	XOffset      uint32
	YOffset      uint32
	BitsPerPixel uint32
	Grayscale    uint32
	Red          fbBitfield
	Green        fbBitfield
	Blue         fbBitfield
	Transp       fbBitfield
	NonStd       uint32
	Activate     uint32
	Height       uint32
	Width        uint32
	AccelFlags   uint32
	PixClock     uint32
	LeftMargin   uint32
	RightMargin  uint32
	UpperMargin  uint32
	LowerMargin  uint32
	HSyncLen     uint32
	VSyncLen     uint32
	Sync         uint32
	VMode        uint32
	Rotate       uint32
	Colorspace   uint32
	Reserved     [4]uint32
}

type fbFixScreenInfo struct {
	ID           [16]byte
	SmemStart    fbULong
	SmemLen      uint32
	Type         uint32
	TypeAux      uint32
	Visual       uint32
	XPanStep     uint16
	YPanStep     uint16
	YWrapStep    uint16
	LineLength   uint32
	MMIOStart    fbULong
	MMIOLen      uint32
	Accel        uint32
	Capabilities uint16
	Reserved     [2]uint16
}

func queryFBInfo(devPath string) (Info, error) {
	f, err := os.OpenFile(devPath, os.O_RDONLY, 0)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	return QueryInfo(f)
}

// QueryInfo probes the framebuffer on the same descriptor used for I/O.
func QueryInfo(f *os.File) (Info, error) {
	var v fbVarScreenInfo
	var fix fbFixScreenInfo
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbiogetVScreenInfo, uintptr(unsafe.Pointer(&v))); e != 0 {
		return Info{}, fmt.Errorf("FBIOGET_VSCREENINFO %s: %w", f.Name(), e)
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbiogetFScreenInfo, uintptr(unsafe.Pointer(&fix))); e != 0 {
		return Info{}, fmt.Errorf("FBIOGET_FSCREENINFO %s: %w", f.Name(), e)
	}
	return Info{
		ID:           string(bytes.TrimRight(fix.ID[:], "\x00")),
		Width:        int(v.XRes),
		Height:       int(v.YRes),
		XOffset:      v.XOffset,
		YOffset:      v.YOffset,
		BitsPerPixel: int(v.BitsPerPixel),
		LineLength:   int(fix.LineLength),
		RedOffset:    int(v.Red.Offset),
		GreenOffset:  int(v.Green.Offset),
		BlueOffset:   int(v.Blue.Offset),
	}, nil
}

func unblankFB(devPath string) error {
	f, err := os.OpenFile(devPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), fbioBlank, fbBlankUnblank)
	if e != 0 {
		return e
	}
	return nil
}

func writeFBFrame(devPath string, frame []byte) error {
	f, err := os.OpenFile(devPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	n, err := f.Write(frame)
	if err != nil {
		return err
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}
