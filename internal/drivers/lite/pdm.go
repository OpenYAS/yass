package lite

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os/exec"
	"sync"
)

const (
	pdmFrameSize      = 48 // 3 sample groups * 8 channels * 2 bytes = 48 bytes
	pdmMaxBatchFrames = 32
	pdmInBufSize      = pdmFrameSize * pdmMaxBatchFrames // 1536 bytes
	pdmOutBufSize     = pdmMaxBatchFrames * 2            // 64 bytes
)

// pdmReader decimates the 48 kHz 8-channel PDM capture of the Lite
// microphone array (4 mics) into 16 kHz mono S16_LE PCM. Each raw frame
// holds 3 stereo sample groups (48 bytes): channels are summed pairwise,
// then the three groups are low-pass filtered and decimated 3:1.
//
// Batch buffering reads up to pdmMaxBatchFrames in one read call from the
// underlying source pipe, reducing syscalls and per-frame overhead up to 32x.
type pdmReader struct {
	src    io.ReadCloser
	cancel context.CancelFunc

	prevX float32
	prevY float32

	inBuf [pdmInBufSize]byte
	inLen int

	outBuf   [pdmOutBufSize]byte
	outStart int
	outEnd   int

	err      error
	once     sync.Once
	closeErr error
}

// src owns the child process and its sole Wait. The transform owns no Cmd.
func newPDMReader(src io.ReadCloser, _ *exec.Cmd, cancel context.CancelFunc) *pdmReader {
	return &pdmReader{src: src, cancel: cancel}
}

func (r *pdmReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	n := 0
	for n < len(p) {
		// 1. Drain pending converted samples from outBuf.
		if r.outStart < r.outEnd {
			k := copy(p[n:], r.outBuf[r.outStart:r.outEnd])
			n += k
			r.outStart += k
			if r.outStart == r.outEnd {
				r.outStart = 0
				r.outEnd = 0
			}
			continue
		}

		// 2. If outBuf is empty and an error was previously noted, return it.
		if r.err != nil {
			if n > 0 {
				return n, nil
			}
			return 0, r.err
		}

		// 3. Read from src until we have at least 1 full frame (pdmFrameSize).
		for r.inLen < pdmFrameSize {
			readN, readErr := r.src.Read(r.inBuf[r.inLen:])
			if readN > 0 {
				r.inLen += readN
			}
			if readErr != nil {
				r.err = readErr
				if r.inLen < pdmFrameSize {
					if r.inLen > 0 && errors.Is(readErr, io.EOF) {
						r.err = io.ErrUnexpectedEOF
					}
					if n > 0 {
						return n, nil
					}
					return 0, r.err
				}
				break
			}
		}

		// 4. Process all available complete frames (up to pdmMaxBatchFrames).
		numFrames := r.inLen / pdmFrameSize
		if numFrames > pdmMaxBatchFrames {
			numFrames = pdmMaxBatchFrames
		}
		if numFrames == 0 {
			if n > 0 {
				return n, nil
			}
			return 0, r.err
		}

		for fIdx := 0; fIdx < numFrames; fIdx++ {
			raw := r.inBuf[fIdx*pdmFrameSize : (fIdx+1)*pdmFrameSize]
			var s [3]int32
			for f := 0; f < 3; f++ {
				for ch := 0; ch < 8; ch += 2 {
					s[f] += int32(int16(binary.LittleEndian.Uint16(raw[f*16+ch*2:])))
				}
				s[f] /= 4
			}
			val := float32((s[0] + 2*s[1] + s[2]) / 4)
			y := (val - r.prevX) + 0.995*r.prevY
			r.prevX = val
			r.prevY = y
			if y > 32767 {
				y = 32767
			} else if y < -32768 {
				y = -32768
			}
			binary.LittleEndian.PutUint16(r.outBuf[fIdx*2:], uint16(int16(y)))
		}

		r.outStart = 0
		r.outEnd = numFrames * 2

		consumed := numFrames * pdmFrameSize
		copy(r.inBuf[:], r.inBuf[consumed:r.inLen])
		r.inLen -= consumed
	}

	return n, nil
}

func (r *pdmReader) Close() error {
	r.once.Do(func() {
		if r.cancel != nil {
			r.cancel()
		}
		r.closeErr = r.src.Close()
	})
	return r.closeErr
}
