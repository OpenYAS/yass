package alsa

import (
	"encoding/binary"
	"io"
	"math"
	"testing"
)

func TestDecimateTo16kMono_AntiAliasingRejection(t *testing.T) {
	measureRMS := func(rate, channels int, micCh []int, freqHz float64) float64 {
		totalFrames := rate / 5 // 200 ms
		src := feed(totalFrames, channels, func(ch, f int) int16 {
			if ch == micCh[0] {
				return int16(12000 * math.Sin(2*math.Pi*freqHz*float64(f)/float64(rate)))
			}
			return 0
		})
		dec := DecimateTo16kMono(rate, channels, micCh)(io.NopCloser(src), nil, nil)
		out, err := io.ReadAll(dec)
		_ = dec.Close()
		if err != nil {
			t.Fatalf("decimate %d Hz / %.0f Hz failed: %v", rate, freqHz, err)
		}
		var sumSq float64
		start := 320 // skip 20 ms startup transient
		samples := len(out) / 2
		for i := start; i < samples; i++ {
			v := float64(int16(binary.LittleEndian.Uint16(out[i*2:])))
			sumSq += v * v
		}
		return math.Sqrt(sumSq / float64(samples-start))
	}

	pass48 := measureRMS(48000, 6, []int{0}, 1000)
	for _, f := range []float64{10000, 16000, 20000} {
		rej := 20 * math.Log10(pass48/math.Max(measureRMS(48000, 6, []int{0}, f), 1e-6))
		t.Logf("48->16 kHz %.0f Hz alias rejection: %.2f dB", f, rej)
		if rej < 50.0 {
			t.Fatalf("insufficient 48->16 kHz rejection at %.0f Hz: %.2f dB", f, rej)
		}
	}

	pass96 := measureRMS(96000, 8, []int{0}, 1000)
	for _, f := range []float64{10000, 16000, 40000, 44000} {
		rej := 20 * math.Log10(pass96/math.Max(measureRMS(96000, 8, []int{0}, f), 1e-6))
		t.Logf("96->16 kHz %.0f Hz alias rejection: %.2f dB", f, rej)
		if rej < 50.0 {
			t.Fatalf("insufficient 96->16 kHz rejection at %.0f Hz: %.2f dB", f, rej)
		}
	}
}

type dataWithEOFMockReader struct {
	chunks [][]byte
	idx    int
}

func (r *dataWithEOFMockReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	chunk := r.chunks[r.idx]
	r.idx++
	n := copy(p, chunk)
	if n < len(chunk) {
		r.chunks[r.idx-1] = chunk[n:]
		r.idx--
		return n, nil
	}
	if r.idx >= len(r.chunks) {
		return n, io.EOF
	}
	return n, nil
}

func TestDecimateTo16kMono_DataWithEOFDraingAllCompleteGroups(t *testing.T) {
	// 33 complete groups at 48 kHz / 1ch: rawBuf holds 33 groups while outBuf
	// processes at most 32 groups per refill, forcing a follow-up Read after
	// base already returned (n > 0, io.EOF).
	const groups = 33
	const framesPerGroup = 3
	pcm := make([]byte, groups*framesPerGroup*2)
	for g := 0; g < groups; g++ {
		for f := 0; f < framesPerGroup; f++ {
			off := (g*framesPerGroup + f) * 2
			binary.LittleEndian.PutUint16(pcm[off:], uint16(1000))
		}
	}

	dec := DecimateTo16kMono(48000, 1, []int{0})(io.NopCloser(&dataWithEOFMockReader{
		chunks: [][]byte{pcm},
	}), nil, nil)
	defer dec.Close()

	// Read with a small buffer as well to exercise multiple Read calls after io.EOF.
	var got []byte
	buf := make([]byte, 16)
	for {
		n, err := dec.Read(buf)
		if n > 0 {
			got = append(got, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	wantBytes := groups * 2
	if len(got) != wantBytes {
		t.Fatalf("DecimateTo16kMono drained %d bytes after data+EOF, want %d", len(got), wantBytes)
	}
}
