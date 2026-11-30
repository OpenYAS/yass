//go:build !linux

package alsa

import (
	"context"
	"io"

	"github.com/OpenYAS/yass/pkg/hal"
)

func openKernelMixer(string) (KernelMixer, error) {
	return nil, hal.ErrUnsupported
}

func openKernelPCM(context.Context, DirectPCMConfig) (io.ReadCloser, error) {
	return nil, hal.ErrUnsupported
}

func openKernelPlayback(context.Context, DirectPCMConfig) (io.WriteCloser, error) {
	return nil, hal.ErrUnsupported
}
