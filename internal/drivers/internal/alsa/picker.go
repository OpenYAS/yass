package alsa

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os/exec"
	"sync"
)

// ChannelPicker extracts zero-based channels from interleaved S16_LE PCM.
// Selection is a caller policy, not a verified microphone/reference map.
// Invalid configuration is reported by Read; the transform signature cannot
// return a construction error. Close delegates only to src, which owns capture.
func ChannelPicker(inChannels int, keep []int) func(src io.ReadCloser, cmd *exec.Cmd, cancel context.CancelFunc) io.ReadCloser {
	selection := append([]int(nil), keep...)
	return func(src io.ReadCloser, _ *exec.Cmd, _ context.CancelFunc) io.ReadCloser {
		return &channelPicker{base: src, inChannels: inChannels, keep: append([]int(nil), selection...)}
	}
}

type channelPicker struct {
	base        io.ReadCloser
	inChannels  int
	keep        []int
	inFrameLen  int
	outFrameLen int

	rawBuf      []byte
	outBuf      []byte
	pending     []byte
	leftoverLen int

	err         error
	initialized bool
	once        sync.Once
	closeErr    error
}

func (p *channelPicker) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if !p.initialized {
		p.initialized = true
		p.err = p.Validate()
		if p.err != nil {
			return 0, p.err
		}
		p.inFrameLen = p.inChannels * 2
		p.outFrameLen = len(p.keep) * 2

		const batchFrames = 512
		p.rawBuf = make([]byte, (batchFrames+1)*p.inFrameLen)
		p.outBuf = make([]byte, (batchFrames+1)*p.outFrameLen)
	}

	n := 0
	for n < len(dst) {
		if len(p.pending) > 0 {
			k := copy(dst[n:], p.pending)
			p.pending = p.pending[k:]
			n += k
			continue
		}

		if p.err != nil {
			if n > 0 {
				return n, nil
			}
			return 0, p.err
		}

		readTarget := p.rawBuf[p.leftoverLen:]
		nr, rerr := p.base.Read(readTarget)
		if nr > 0 {
			total := p.leftoverLen + nr
			completeFrames := total / p.inFrameLen
			if completeFrames > 0 {
				for f := 0; f < completeFrames; f++ {
					inBase := f * p.inFrameLen
					outBase := f * p.outFrameLen
					for i, ch := range p.keep {
						srcPos := inBase + ch*2
						dstPos := outBase + i*2
						p.outBuf[dstPos] = p.rawBuf[srcPos]
						p.outBuf[dstPos+1] = p.rawBuf[srcPos+1]
					}
				}

				consumedBytes := completeFrames * p.inFrameLen
				p.pending = p.outBuf[:completeFrames*p.outFrameLen]

				rem := total - consumedBytes
				if rem > 0 {
					copy(p.rawBuf[:rem], p.rawBuf[consumedBytes:total])
				}
				p.leftoverLen = rem
			} else {
				p.leftoverLen = total
			}
		}

		if rerr != nil {
			if rerr == io.EOF && p.leftoverLen > 0 {
				p.err = io.ErrUnexpectedEOF
			} else {
				p.err = rerr
			}
			if len(p.pending) == 0 {
				if n > 0 {
					return n, nil
				}
				return 0, p.err
			}
		}
	}
	return n, nil
}

func (p *channelPicker) Close() error {
	p.once.Do(func() { p.closeErr = p.base.Close() })
	return p.closeErr
}

// Validate rejects empty, unsafe or out-of-range selections before allocation.
func (p *channelPicker) Validate() error {
	// ALSA's supported channel count is bounded; avoid integer overflow or
	// unbounded scratch allocations on malformed configuration.
	if p.inChannels <= 0 || p.inChannels > 1024 || len(p.keep) == 0 || len(p.keep) > 1024 {
		return fmt.Errorf("invalid channel picker dimensions: %d input, %d output", p.inChannels, len(p.keep))
	}
	for _, ch := range p.keep {
		if ch < 0 || ch >= p.inChannels {
			return fmt.Errorf("channel %d out of range 0..%d", ch, p.inChannels-1)
		}
	}
	return nil
}

// DecimateTo16kMono averages micChannels from interleaved S16_LE PCM at 48 kHz
// (3:1) or 96 kHz (6:1), applies linear-phase smoothing and a DC blocker, and
// emits 16 kHz mono S16_LE PCM suitable for Wakeword/ASR/Spotter.
func DecimateTo16kMono(inRate, inChannels int, micChannels []int) func(src io.ReadCloser, cmd *exec.Cmd, cancel context.CancelFunc) io.ReadCloser {
	chans := append([]int(nil), micChannels...)
	return func(src io.ReadCloser, _ *exec.Cmd, _ context.CancelFunc) io.ReadCloser {
		return &decimator16k{
			base:       src,
			inRate:     inRate,
			inChannels: inChannels,
			mics:       append([]int(nil), chans...),
		}
	}
}

const (
	decimFIRLen48 = 27
	decimFIRLen96 = 53
)

// buildDecimFIR populates a symmetric Hamming-windowed sinc low-pass FIR (fc = 5800 Hz, sum = 1).
func buildDecimFIR(dst []float32, sampleRate int) {
	fc := 5800.0 / float64(sampleRate)
	n := len(dst)
	mid := (n - 1) / 2
	var sum float64
	for i := 0; i < n; i++ {
		k := float64(i - mid)
		var h float64
		if k == 0 {
			h = 2 * fc
		} else {
			h = math.Sin(2*math.Pi*fc*k) / (math.Pi * k)
		}
		w := 0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(n-1))
		v := h * w
		dst[i] = float32(v)
		sum += v
	}
	inv := float32(1.0 / sum)
	for i := range dst {
		dst[i] *= inv
	}
}

var (
	decimAATaps48 = func() (taps [decimFIRLen48]float32) { buildDecimFIR(taps[:], 48000); return }()
	decimAATaps96 = func() (taps [decimFIRLen96]float32) { buildDecimFIR(taps[:], 96000); return }()
)

type decimator16k struct {
	base       io.ReadCloser
	inRate     int
	inChannels int
	mics       []int

	factor      int
	inFrameLen  int
	inGroupLen  int
	taps        []float32
	firBuf      [decimFIRLen96]float32
	bufPos      int
	rawBuf      []byte
	rawLen      int
	outBuf      []byte
	outPending  []byte
	prevX       float32
	prevY       float32
	initialized bool
	err         error
	once        sync.Once
	closeErr    error
}

func (d *decimator16k) validate() error {
	if d.inRate != 48000 && d.inRate != 96000 {
		return fmt.Errorf("decimator requires 48000 or 96000 Hz input, got %d", d.inRate)
	}
	if d.inChannels <= 0 || d.inChannels > 1024 || len(d.mics) == 0 || len(d.mics) > d.inChannels {
		return fmt.Errorf("invalid decimator dimensions: %d input, %d mics", d.inChannels, len(d.mics))
	}
	for _, ch := range d.mics {
		if ch < 0 || ch >= d.inChannels {
			return fmt.Errorf("mic channel %d out of range 0..%d", ch, d.inChannels-1)
		}
	}
	return nil
}

func (d *decimator16k) Read(dst []byte) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if !d.initialized {
		d.initialized = true
		if err := d.validate(); err != nil {
			d.err = err
			return 0, err
		}
		d.factor = d.inRate / 16000
		if d.inRate == 96000 {
			d.taps = decimAATaps96[:]
		} else {
			d.taps = decimAATaps48[:]
		}
		d.bufPos = len(d.taps) - d.factor
		d.inFrameLen = d.inChannels * 2
		d.inGroupLen = d.inFrameLen * d.factor
		const batchGroups = 32
		d.rawBuf = make([]byte, (batchGroups+1)*d.inGroupLen)
		d.outBuf = make([]byte, batchGroups*2)
	}

	n := 0
	nTaps := len(d.taps)
	for n < len(dst) {
		if len(d.outPending) > 0 {
			k := copy(dst[n:], d.outPending)
			d.outPending = d.outPending[k:]
			n += k
			continue
		}
		if d.err != nil && d.rawLen < d.inGroupLen {
			if d.rawLen > 0 && d.err == io.EOF {
				d.err = io.ErrUnexpectedEOF
			}
			if n > 0 {
				return n, nil
			}
			return 0, d.err
		}

		for d.rawLen < d.inGroupLen {
			nr, rerr := d.base.Read(d.rawBuf[d.rawLen:])
			if nr > 0 {
				d.rawLen += nr
			}
			if rerr != nil {
				d.err = rerr
				if d.rawLen < d.inGroupLen {
					if d.rawLen > 0 && rerr == io.EOF {
						d.err = io.ErrUnexpectedEOF
					}
					if n > 0 {
						return n, nil
					}
					return 0, d.err
				}
				break
			}
		}

		groups := d.rawLen / d.inGroupLen
		if maxG := len(d.outBuf) / 2; groups > maxG {
			groups = maxG
		}
		micCount := float32(len(d.mics))
		for g := 0; g < groups; g++ {
			baseOff := g * d.inGroupLen
			for f := 0; f < d.factor; f++ {
				frameOff := baseOff + f*d.inFrameLen
				var sum float32
				for _, ch := range d.mics {
					sum += float32(int16(binary.LittleEndian.Uint16(d.rawBuf[frameOff+ch*2:])))
				}
				d.firBuf[d.bufPos] = sum / micCount
				d.bufPos++
			}
			var val float32
			for t := 0; t < nTaps; t++ {
				val += d.taps[t] * d.firBuf[t]
			}
			copy(d.firBuf[:], d.firBuf[d.factor:nTaps])
			d.bufPos = nTaps - d.factor
			y := (val - d.prevX) + 0.995*d.prevY
			d.prevX = val
			d.prevY = y
			if y > 32767 {
				y = 32767
			} else if y < -32768 {
				y = -32768
			}
			binary.LittleEndian.PutUint16(d.outBuf[g*2:], uint16(int16(y)))
		}
		d.outPending = d.outBuf[:groups*2]
		consumed := groups * d.inGroupLen
		if rem := d.rawLen - consumed; rem > 0 {
			copy(d.rawBuf[:rem], d.rawBuf[consumed:d.rawLen])
		}
		d.rawLen -= consumed
	}
	return n, nil
}

func (d *decimator16k) Close() error {
	d.once.Do(func() { d.closeErr = d.base.Close() })
	return d.closeErr
}
