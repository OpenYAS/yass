package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// ScaleS16LE applies a linear 0..100 percent gain to signed little-endian
// samples. It always returns a copy; the caller's payload is never modified.
func ScaleS16LE(pcm []byte, volume int) ([]byte, error) {
	if volume < 0 || volume > 100 {
		return nil, fmt.Errorf("PCM gain outside 0..100: %d", volume)
	}
	if len(pcm)%2 != 0 {
		return nil, fmt.Errorf("truncated S16_LE sample")
	}
	out := make([]byte, len(pcm))
	if volume == 0 {
		return out, nil
	}
	if volume == 100 {
		copy(out, pcm)
		return out, nil
	}
	vol := int32(volume)
	for i := 0; i < len(pcm); i += 2 {
		sample := int32(int16(uint16(pcm[i]) | uint16(pcm[i+1])<<8))
		scaled := int16(sample * vol / 100)
		out[i] = byte(scaled)
		out[i+1] = byte(scaled >> 8)
	}
	return out, nil
}

type wavSpan struct{ start, end int }

func parseWAVSpans(data []byte) (PCMFormat, int, []wavSpan, error) {
	fail := func(reason string) (PCMFormat, int, []wavSpan, error) {
		return PCMFormat{}, 0, nil, fmt.Errorf("WAV: %s", reason)
	}
	if !IsWAV(data) {
		return fail("missing RIFF/WAVE header")
	}
	end64 := uint64(binary.LittleEndian.Uint32(data[4:8])) + 8
	if end64 < 12 || end64 > uint64(len(data)) {
		return fail("truncated RIFF payload")
	}
	end := int(end64)
	var format PCMFormat
	var spans []wavSpan
	var blockAlign int
	seenFmt := false
	for pos := 12; pos < end; {
		if end-pos < 8 {
			return fail("truncated chunk header")
		}
		size := uint64(binary.LittleEndian.Uint32(data[pos+4:]))
		start := pos + 8
		chunkEnd := uint64(start) + size
		next := chunkEnd + (size & 1)
		if next > uint64(end) {
			return fail("truncated chunk or padding")
		}
		switch string(data[pos : pos+4]) {
		case "fmt ":
			if seenFmt {
				return fail("duplicate format chunk")
			}
			seenFmt = true
			if size < 16 {
				return fail("short format chunk")
			}
			b := data[start:int(chunkEnd)]
			if binary.LittleEndian.Uint16(b) != 1 || binary.LittleEndian.Uint16(b[14:]) != 16 {
				return fail("unsupported encoding (requires PCM S16_LE)")
			}
			format = PCMFormat{SampleRate: int(binary.LittleEndian.Uint32(b[4:])), Channels: int(binary.LittleEndian.Uint16(b[2:]))}
			blockAlign = int(binary.LittleEndian.Uint16(b[12:]))
			if format.Channels <= 0 || format.Channels > 1024 || (format.SampleRate < MinSampleRate || format.SampleRate > MaxSampleRate) || blockAlign != format.Channels*2 || uint64(binary.LittleEndian.Uint32(b[8:])) != uint64(format.SampleRate)*uint64(blockAlign) {
				return fail("invalid PCM format dimensions")
			}
		case "data":
			spans = append(spans, wavSpan{start, int(chunkEnd)})
		}
		pos = int(next)
	}
	if !seenFmt || len(spans) == 0 {
		return fail("missing format or data chunk")
	}
	for _, span := range spans {
		if (span.end-span.start)%blockAlign != 0 {
			return fail("truncated PCM frame")
		}
	}
	return format, blockAlign, spans, nil
}

// ScaleWAV scales PCM S16_LE data chunks while preserving all RIFF headers,
// unknown chunks and padding. Other encodings (including float, extensible,
// compressed and non-16-bit PCM) fail explicitly rather than corrupting audio.
// The returned format describes the file, not the playback defaults.
func ScaleWAV(data []byte, volume int) ([]byte, PCMFormat, error) {
	format, _, spans, err := parseWAVSpans(data)
	if err != nil {
		return nil, PCMFormat{}, err
	}
	out := append([]byte(nil), data...)
	for _, span := range spans {
		scaled, err := ScaleS16LE(data[span.start:span.end], volume)
		if err != nil {
			return nil, PCMFormat{}, err
		}
		copy(out[span.start:span.end], scaled)
	}
	return out, format, nil
}

// ExtractWAVPCM validates a RIFF/WAVE S16_LE buffer and returns its format and
// raw interleaved PCM payload.
func ExtractWAVPCM(data []byte) (PCMFormat, []byte, error) {
	format, _, spans, err := parseWAVSpans(data)
	if err != nil {
		return PCMFormat{}, nil, err
	}
	if len(spans) == 1 {
		return format, data[spans[0].start:spans[0].end], nil
	}
	total := 0
	for _, s := range spans {
		total += s.end - s.start
	}
	pcm := make([]byte, 0, total)
	for _, s := range spans {
		pcm = append(pcm, data[s.start:s.end]...)
	}
	return format, pcm, nil
}

// StripWAVReader reads a RIFF/WAVE header from r and returns the parsed S16_LE
// PCM format plus a reader positioned at the start of the audio data payload.
func StripWAVReader(r io.Reader) (PCMFormat, io.Reader, error) {
	if r == nil {
		return PCMFormat{}, nil, errors.New("WAV: nil reader")
	}
	var riff [12]byte
	if _, err := io.ReadFull(r, riff[:]); err != nil {
		return PCMFormat{}, nil, fmt.Errorf("WAV: read header: %w", err)
	}
	if !IsWAV(riff[:]) {
		return PCMFormat{}, nil, errors.New("WAV: missing RIFF/WAVE header")
	}
	var format PCMFormat
	seenFmt := false
	for chunks := 0; chunks < 64; chunks++ {
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return PCMFormat{}, nil, fmt.Errorf("WAV: read chunk header: %w", err)
		}
		id := string(hdr[:4])
		size := uint64(binary.LittleEndian.Uint32(hdr[4:8]))
		switch id {
		case "fmt ":
			if seenFmt {
				return PCMFormat{}, nil, errors.New("WAV: duplicate format chunk")
			}
			if size < 16 || size > 4096 {
				return PCMFormat{}, nil, errors.New("WAV: unsupported format chunk size")
			}
			buf := make([]byte, size)
			if _, err := io.ReadFull(r, buf); err != nil {
				return PCMFormat{}, nil, fmt.Errorf("WAV: read fmt chunk: %w", err)
			}
			if size&1 == 1 {
				if _, err := io.CopyN(io.Discard, r, 1); err != nil {
					return PCMFormat{}, nil, err
				}
			}
			if binary.LittleEndian.Uint16(buf) != 1 || binary.LittleEndian.Uint16(buf[14:]) != 16 {
				return PCMFormat{}, nil, errors.New("WAV: unsupported encoding (requires PCM S16_LE)")
			}
			format = PCMFormat{
				Channels:   int(binary.LittleEndian.Uint16(buf[2:])),
				SampleRate: int(binary.LittleEndian.Uint32(buf[4:])),
			}
			blockAlign := int(binary.LittleEndian.Uint16(buf[12:]))
			if format.Channels <= 0 || format.Channels > 1024 ||
				format.SampleRate < MinSampleRate || format.SampleRate > MaxSampleRate ||
				blockAlign != format.Channels*2 ||
				uint64(binary.LittleEndian.Uint32(buf[8:])) != uint64(format.SampleRate)*uint64(blockAlign) {
				return PCMFormat{}, nil, errors.New("WAV: invalid PCM format dimensions")
			}
			seenFmt = true
		case "data":
			if !seenFmt {
				return PCMFormat{}, nil, errors.New("WAV: data chunk before fmt chunk")
			}
			if size > 0 && size < 0xffffffff {
				return format, io.LimitReader(r, int64(size)), nil
			}
			return format, r, nil
		default:
			if size > 1<<20 {
				return PCMFormat{}, nil, errors.New("WAV: oversized metadata chunk")
			}
			if _, err := io.CopyN(io.Discard, r, int64(size+(size&1))); err != nil {
				return PCMFormat{}, nil, fmt.Errorf("WAV: skip chunk %q: %w", id, err)
			}
		}
	}
	return PCMFormat{}, nil, errors.New("WAV: missing data chunk")
}

// ParseWAVHeader inspects RIFF/WAVE data and returns its audio format, data chunk size and exact duration.
func ParseWAVHeader(data []byte) (PCMFormat, int, time.Duration, error) {
	if !IsWAV(data) {
		return PCMFormat{}, 0, 0, errors.New("missing RIFF/WAVE header")
	}
	end64 := uint64(binary.LittleEndian.Uint32(data[4:8])) + 8
	if end64 < 12 || end64 > uint64(len(data)) {
		return PCMFormat{}, 0, 0, errors.New("truncated RIFF payload")
	}
	end := int(end64)
	var format PCMFormat
	var totalData int
	seenFmt := false
	var blockAlign int
	for pos := 12; pos < end; {
		if end-pos < 8 {
			break
		}
		size := uint64(binary.LittleEndian.Uint32(data[pos+4:]))
		start := pos + 8
		chunkEnd := uint64(start) + size
		next := chunkEnd + (size & 1)
		if next > uint64(end) {
			break
		}
		switch string(data[pos : pos+4]) {
		case "fmt ":
			if !seenFmt && size >= 14 {
				seenFmt = true
				b := data[start:int(chunkEnd)]
				format = PCMFormat{
					Channels:   int(binary.LittleEndian.Uint16(b[2:])),
					SampleRate: int(binary.LittleEndian.Uint32(b[4:])),
				}
				if size >= 14 {
					blockAlign = int(binary.LittleEndian.Uint16(b[12:]))
				}
			}
		case "data":
			totalData += int(size)
		}
		pos = int(next)
	}
	if !seenFmt || format.SampleRate <= 0 || format.Channels <= 0 {
		return PCMFormat{}, 0, 0, errors.New("invalid or missing fmt chunk")
	}
	if blockAlign <= 0 {
		blockAlign = format.Channels * 2
	}
	dur := time.Duration(float64(totalData) / float64(format.SampleRate*blockAlign) * float64(time.Second))
	return format, totalData, dur, nil
}
