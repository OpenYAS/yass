//go:build !linux

package fbscreen

import (
	"io"
	"os"

	"github.com/OpenYAS/yass/pkg/hal"
)

func queryFBInfo(string) (Info, error) { return Info{}, hal.ErrUnsupported }
func QueryInfo(*os.File) (Info, error) { return Info{}, hal.ErrUnsupported }
func unblankFB(string) error           { return hal.ErrUnsupported }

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
