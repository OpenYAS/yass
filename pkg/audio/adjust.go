package audio

import (
	"github.com/OpenYAS/yass/pkg/hal"
)

// AdjustVolume reads the current volume, applies delta, clamps to
// [0,100] and sets the result. Works with any hal.AudioController.
func AdjustVolume(c hal.AudioController, delta int) (int, error) {
	cur, err := c.Volume()
	if err != nil {
		return 0, err
	}
	newVol := cur + delta
	if newVol < 0 {
		newVol = 0
	} else if newVol > 100 {
		newVol = 100
	}
	if err := c.SetVolume(newVol); err != nil {
		return cur, err
	}
	return newVol, nil
}
