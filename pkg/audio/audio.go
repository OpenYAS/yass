// Package audio contains shared PCM helpers used by the station audio
// drivers: format parsing, channel duplication and feedback chime
// synthesis. The package is pure computation and never touches hardware.
package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"mime"
	"strconv"
	"strings"
)

// PCMFormat describes a raw PCM payload.
type PCMFormat struct {
	SampleRate int
	Channels   int
}

// MinSampleRate and MaxSampleRate bound the accepted PCM rate.
const (
	MinSampleRate = 8000
	MaxSampleRate = 192000
)

// IsWAV reports whether data starts with a RIFF/WAVE header, in which
// case aplay parses rate and channels from the file itself.
func IsWAV(data []byte) bool {
	return len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE"
}

// WrapWAV wraps raw S16_LE PCM data in a 44-byte RIFF/WAVE header.
// It validates that sampleRate is within MinSampleRate..MaxSampleRate,
// channels is 1 or 2, and len(pcm) is a multiple of frame size (channels*2)
// and fits within uint32 RIFF size limits.
func WrapWAV(pcm []byte, sampleRate, channels int) ([]byte, error) {
	if sampleRate < MinSampleRate || sampleRate > MaxSampleRate {
		return nil, fmt.Errorf("sample rate %d outside %d..%d", sampleRate, MinSampleRate, MaxSampleRate)
	}
	if channels != 1 && channels != 2 {
		return nil, fmt.Errorf("channels %d must be 1 or 2", channels)
	}
	frameSize := channels * 2
	if len(pcm)%frameSize != 0 {
		return nil, fmt.Errorf("pcm length %d not aligned to frame size %d", len(pcm), frameSize)
	}
	const maxWavData = math.MaxUint32 - 36
	if uint64(len(pcm)) > maxWavData {
		return nil, errors.New("pcm payload exceeds maximum WAV size")
	}

	totalLen := 44 + len(pcm)
	out := make([]byte, totalLen)

	// RIFF chunk descriptor
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(pcm)+36))
	copy(out[8:12], "WAVE")

	// fmt sub-chunk
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16) // Subchunk1Size for PCM
	binary.LittleEndian.PutUint16(out[20:22], 1)  // AudioFormat 1 = PCM
	binary.LittleEndian.PutUint16(out[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(out[24:28], uint32(sampleRate))
	byteRate := uint32(sampleRate * channels * 2)
	binary.LittleEndian.PutUint32(out[28:32], byteRate)
	blockAlign := uint16(channels * 2)
	binary.LittleEndian.PutUint16(out[32:34], blockAlign)
	binary.LittleEndian.PutUint16(out[34:36], 16) // BitsPerSample = 16 for S16_LE

	// data sub-chunk
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(len(pcm)))
	copy(out[44:], pcm)

	return out, nil
}

// ParseFormat parses a format string such as
// "audio/x-pcm;rate=48000;channels=2" into a PCMFormat. Default values
// are taken from def. WAV payloads bypass this parser entirely.
func ParseFormat(format string, def PCMFormat) (PCMFormat, error) {
	out := def
	if out.SampleRate <= 0 {
		out.SampleRate = 48000
	}
	if out.Channels <= 0 {
		out.Channels = 1
	}
	if strings.TrimSpace(format) == "" {
		return out, nil
	}

	mediaType, params, err := mime.ParseMediaType(format)
	if err != nil {
		return PCMFormat{}, fmt.Errorf("audio format: %w", err)
	}
	if mediaType != "audio/x-pcm" && mediaType != "audio/pcm" {
		return PCMFormat{}, fmt.Errorf("unsupported audio format %q", mediaType)
	}
	if v := params["rate"]; v != "" {
		r, err := strconv.Atoi(v)
		if err != nil || r < MinSampleRate || r > MaxSampleRate {
			return PCMFormat{}, errors.New("invalid PCM rate")
		}
		out.SampleRate = r
	}
	if v := params["channels"]; v != "" {
		c, err := strconv.Atoi(v)
		if err != nil || (c != 1 && c != 2) {
			return PCMFormat{}, errors.New("invalid PCM channels")
		}
		out.Channels = c
	}
	return out, nil
}

// MonoToStereo duplicates every 16-bit LE mono sample into both stereo
// channels. Some hardware amplifiers only accept stereo output.
func MonoToStereo(pcm []byte) []byte {
	numSamples := len(pcm) / 2
	stereo := make([]byte, numSamples*4)
	for i := 0; i < numSamples; i++ {
		b0 := pcm[i*2]
		b1 := pcm[i*2+1]
		stereo[i*4+0] = b0
		stereo[i*4+1] = b1
		stereo[i*4+2] = b0
		stereo[i*4+3] = b1
	}
	return stereo
}

// Chime is the second-level description of one feedback tone.
type Chime struct {
	Freq1    int // first tone frequency in Hz
	Samples1 int // first tone duration in samples
	Freq2    int // second tone frequency in Hz
	Samples2 int // second tone duration in samples
}

// Playback sample rate used by the generated chimes.
const ChimeSampleRate = 48000

// Named chimes. Values were recovered from the stock firmware behavior:
// a rising two-tone activation signal, a falling cancel signal and a low
// error buzz.
var (
	ChimeActivation = Chime{Freq1: 880, Samples1: 3840, Freq2: 1175, Samples2: 5760}
	ChimeCancel     = Chime{Freq1: 600, Samples1: 3840, Freq2: 400, Samples2: 5760}
	ChimeError      = Chime{Freq1: 350, Samples1: 4800, Freq2: 250, Samples2: 4800}
)

// GenerateChime renders a two-tone square-wave chime as interleaved
// stereo S16_LE PCM at ChimeSampleRate.
func GenerateChime(c Chime) []byte {
	// Public configurations must not cause division by zero, integer
	// overflow or unbounded allocation. Feedback tones are limited to one
	// minute total; invalid configurations return nil.
	const maxSamples = ChimeSampleRate * 60
	if c.Freq1 <= 0 || c.Freq2 <= 0 || c.Freq1 > ChimeSampleRate || c.Freq2 > ChimeSampleRate ||
		c.Samples1 < 0 || c.Samples2 < 0 || c.Samples1 > maxSamples || c.Samples2 > maxSamples-c.Samples1 {
		return nil
	}
	out := make([]byte, (c.Samples1+c.Samples2)*4) // stereo: 4 bytes per frame
	period1 := ChimeSampleRate / c.Freq1
	period2 := ChimeSampleRate / c.Freq2

	pos := 0
	for i := 0; i < c.Samples1; i++ {
		var val int16 = 8000
		if (i % period1) >= (period1 / 2) {
			val = -8000
		}
		binary.LittleEndian.PutUint16(out[pos:], uint16(val))
		binary.LittleEndian.PutUint16(out[pos+2:], uint16(val))
		pos += 4
	}
	for i := 0; i < c.Samples2; i++ {
		var val int16 = 10000
		if (i % period2) >= (period2 / 2) {
			val = -10000
		}
		binary.LittleEndian.PutUint16(out[pos:], uint16(val))
		binary.LittleEndian.PutUint16(out[pos+2:], uint16(val))
		pos += 4
	}
	return out
}
