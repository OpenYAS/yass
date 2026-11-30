//go:build !linux

package evdev

import (
	"io"

	"yass/pkg/hal"
)

func readMuteKey(io.ReadCloser) (bool, error)    { return false, hal.ErrUnsupported }
func readMuteSwitch(io.ReadCloser) (bool, error) { return false, hal.ErrUnsupported }
