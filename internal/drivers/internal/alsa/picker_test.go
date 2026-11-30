package alsa

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
)

func feed(frames int, chans int, value func(ch, f int) int16) *bytes.Buffer {
	b := &bytes.Buffer{}
	var s [2]byte
	for f := 0; f < frames; f++ {
		for ch := 0; ch < chans; ch++ {
			binary.LittleEndian.PutUint16(s[:], uint16(value(ch, f)))
			b.Write(s[:])
		}
	}
	return b
}

func TestChannelPicker_Selection(t *testing.T) {
	// 4 channels, keep {3, 0}: out frame = (ch3, ch0).
	src := feed(5, 4, func(ch, f int) int16 { return int16(ch*100 + f) })
	pick := &channelPicker{inChannels: 4, keep: []int{3, 0}}
	pick.base = &baseCloser{r: io.NopCloser(src)}

	var got []byte
	buf := make([]byte, 3)
	for {
		n, err := pick.Read(buf)
		got = append(got, buf[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	want := &bytes.Buffer{}
	var s [2]byte
	for f := 0; f < 5; f++ {
		binary.LittleEndian.PutUint16(s[:], uint16(3*100+f))
		want.Write(s[:])
		binary.LittleEndian.PutUint16(s[:], uint16(0*100+f))
		want.Write(s[:])
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("picker output mismatch:\n got %x\nwant %x", got, want.Bytes())
	}
}

type baseCloser struct{ r io.ReadCloser }

func (b *baseCloser) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *baseCloser) Close() error               { return b.r.Close() }

func TestChannelPicker_Validate(t *testing.T) {
	p := &channelPicker{inChannels: 13, keep: []int{0, 2, 3, 4, 5, 6}}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid picker rejected: %v", err)
	}
	bad := &channelPicker{inChannels: 13, keep: []int{0, 13}}
	if err := bad.Validate(); err == nil {
		t.Fatal("out-of-range channel accepted")
	}
}

type trackedSource struct {
	io.Reader
	closed atomic.Int32
	err    error
}

func (s *trackedSource) Close() error { s.closed.Add(1); return s.err }

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }
func TestChannelPickerConstructionErrorsAndDynamicScratch(t *testing.T) {
	for _, tc := range []struct {
		n    int
		keep []int
	}{{0, []int{0}}, {-1, []int{0}}, {4, nil}, {4, []int{4}}, {4, []int{-1}}, {int(^uint(0) >> 1), []int{0}}} {
		p := ChannelPicker(tc.n, tc.keep)(io.NopCloser(bytes.NewReader(nil)), nil, nil)
		if _, err := p.Read(make([]byte, 8)); err == nil {
			t.Fatalf("accepted %v", tc)
		}
	}
	keep := []int{7, 6, 5, 4, 3, 2, 1, 0}
	transform := ChannelPicker(8, keep)
	keep[0] = -1
	src := &trackedSource{Reader: feed(2, 8, func(ch, f int) int16 { return int16(ch + f) })}
	p := transform(src, nil, nil)
	got, err := io.ReadAll(p)
	if err != nil || len(got) != 32 || binary.LittleEndian.Uint16(got) != 7 {
		t.Fatalf("dynamic scratch/clone: %x %v", got, err)
	}
	var wg sync.WaitGroup
	for j := 0; j < 8; j++ {
		wg.Add(1)
		go func() { defer wg.Done(); p.Close() }()
	}
	wg.Wait()
	if src.closed.Load() != 1 {
		t.Fatalf("source Close calls=%d", src.closed.Load())
	}
}
func TestChannelPickerPreservesReadErrors(t *testing.T) {
	sentinel := errors.New("source broke")
	for _, tc := range []struct {
		reader io.Reader
		want   error
	}{{bytes.NewReader([]byte{1}), io.ErrUnexpectedEOF}, {errorReader{sentinel}, sentinel}, {io.MultiReader(bytes.NewReader([]byte{1, 2, 3, 4}), errorReader{sentinel}), sentinel}} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := ChannelPicker(2, []int{0})(io.NopCloser(tc.reader), nil, cancel)
		_, err := io.ReadAll(p)
		if !errors.Is(err, tc.want) {
			t.Fatalf("got %v want %v", err, tc.want)
		}
		p.Close()
		if ctx.Err() != nil {
			t.Fatal("transform must delegate cancellation to source owner")
		}
	}
}

type chunkReader struct {
	data      []byte
	chunkSize int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := c.chunkSize
	if n > len(c.data) {
		n = len(c.data)
	}
	if n > len(p) {
		n = len(p)
	}
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

type countingReader struct {
	r     io.Reader
	calls int
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.calls++
	return c.r.Read(p)
}

func TestChannelPicker_FragmentedAndArbitraryDst(t *testing.T) {
	// 100 frames of 8-channel S16_LE PCM = 100 * 16 = 1600 bytes
	numFrames := 100
	srcBuf := feed(numFrames, 8, func(ch, f int) int16 {
		return int16(ch*1000 + f)
	}).Bytes()

	// Target channels: 4 physical microphones {0, 2, 4, 6}
	keep := []int{0, 2, 4, 6}

	// Reference expected output
	var expected bytes.Buffer
	var s [2]byte
	for f := 0; f < numFrames; f++ {
		for _, ch := range keep {
			binary.LittleEndian.PutUint16(s[:], uint16(ch*1000+f))
			expected.Write(s[:])
		}
	}
	want := expected.Bytes()

	// Test various source chunk sizes (including fragmented 1, 3, 7 bytes)
	// and various destination read buffer sizes (1, 5, 12, 1024 bytes)
	for _, srcChunk := range []int{1, 3, 7, 16, 64, 512} {
		for _, dstChunk := range []int{1, 5, 8, 15, 64, 256, 2048} {
			src := &chunkReader{data: append([]byte(nil), srcBuf...), chunkSize: srcChunk}
			picker := ChannelPicker(8, keep)(io.NopCloser(src), nil, nil)

			var got bytes.Buffer
			buf := make([]byte, dstChunk)
			for {
				n, err := picker.Read(buf)
				if n > 0 {
					got.Write(buf[:n])
				}
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("srcChunk=%d dstChunk=%d Read error: %v", srcChunk, dstChunk, err)
				}
			}

			if !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("srcChunk=%d dstChunk=%d: output mismatch! len(got)=%d, len(want)=%d",
					srcChunk, dstChunk, got.Len(), len(want))
			}
		}
	}
}

func TestChannelPicker_OneSecond48kHz_ReadCount(t *testing.T) {
	// 48,000 frames of 8-channel S16_LE = 48,000 * 16 = 768,000 bytes
	numFrames := 48000
	srcBuf := feed(numFrames, 8, func(ch, f int) int16 {
		return int16(ch*100 + (f % 50))
	}).Bytes()

	keep := []int{0, 2, 4, 6}
	rawSrc := bytes.NewReader(srcBuf)
	counter := &countingReader{r: rawSrc}

	picker := ChannelPicker(8, keep)(io.NopCloser(counter), nil, nil)

	// Consumer reads in 4096-byte blocks
	readBuf := make([]byte, 4096)
	var totalRead int
	for {
		n, err := picker.Read(readBuf)
		totalRead += n
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	// 48000 frames * 4 channels * 2 bytes = 384,000 bytes
	expectedBytes := numFrames * len(keep) * 2
	if totalRead != expectedBytes {
		t.Fatalf("expected %d bytes, got %d", expectedBytes, totalRead)
	}

	// Previously: 48,001 calls to Read!
	// Now: with batchFrames=512, 768,000 / (512*16) ~ 94 calls!
	t.Logf("1 second 48kHz 8ch PCM processed: total source Read calls = %d (was ~48001)", counter.calls)
	if counter.calls > 200 {
		t.Fatalf("too many Read calls on source: %d (expected < 150)", counter.calls)
	}
}

func BenchmarkChannelPicker(b *testing.B) {
	// 48000 frames of 8-channel S16_LE PCM (1 second of audio)
	numFrames := 48000
	srcBuf := feed(numFrames, 8, func(ch, f int) int16 {
		return int16(ch*100 + (f % 100))
	}).Bytes()
	keep := []int{0, 2, 4, 6}

	b.SetBytes(int64(len(srcBuf)))
	b.ResetTimer()
	b.ReportAllocs()

	dst := make([]byte, 4096)
	for i := 0; i < b.N; i++ {
		src := bytes.NewReader(srcBuf)
		picker := ChannelPicker(8, keep)(io.NopCloser(src), nil, nil)
		for {
			_, err := picker.Read(dst)
			if err == io.EOF {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
	}
}

type loopingReader struct {
	data []byte
	pos  int
}

func TestDecimateTo16kMono_96kHzAnd48kHz(t *testing.T) {
	// 1) 96 kHz, 13 channels (orion layout): 6 groups -> 6 output samples @ 16 kHz.
	src96 := feed(36, 13, func(ch, f int) int16 {
		if ch >= 6 {
			return 12000 // speaker ref / ultrasound channels must be ignored
		}
		if (f/6)%2 == 0 {
			return 2000
		}
		return -2000
	})
	dec96 := DecimateTo16kMono(96000, 13, []int{0, 1, 2, 3, 4, 5})(io.NopCloser(src96), nil, nil)
	out96, err := io.ReadAll(dec96)
	_ = dec96.Close()
	if err != nil {
		t.Fatalf("decimate 96k error: %v", err)
	}
	if len(out96) != 12 {
		t.Fatalf("expected 12 bytes (6 samples @ 16kHz), got %d", len(out96))
	}

	// 2) 48 kHz, 8 channels: 6 frames -> 2 output samples @ 16 kHz.
	src48 := feed(6, 8, func(ch, f int) int16 {
		if ch%2 == 0 {
			return int16((f + 1) * 500)
		}
		return 0
	})
	dec48 := DecimateTo16kMono(48000, 8, []int{0, 2, 4, 6})(io.NopCloser(src48), nil, nil)
	out48, err := io.ReadAll(dec48)
	_ = dec48.Close()
	if err != nil {
		t.Fatalf("decimate 48k error: %v", err)
	}
	if len(out48) != 4 {
		t.Fatalf("expected 4 bytes (2 samples @ 16kHz), got %d", len(out48))
	}
}

func (l *loopingReader) Read(p []byte) (int, error) {
	n := copy(p, l.data[l.pos:])
	l.pos += n
	if l.pos >= len(l.data) {
		l.pos = 0
	}
	return n, nil
}

func BenchmarkChannelPicker_SteadyState(b *testing.B) {
	numFrames := 48000
	srcBuf := feed(numFrames, 8, func(ch, f int) int16 {
		return int16(ch*100 + (f % 100))
	}).Bytes()
	keep := []int{0, 2, 4, 6}

	loop := &loopingReader{data: srcBuf}
	picker := ChannelPicker(8, keep)(io.NopCloser(loop), nil, nil)
	dst := make([]byte, 4096)

	// Warm up
	_, _ = picker.Read(dst)

	b.SetBytes(4096)
	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_, err := picker.Read(dst)
		if err != nil {
			b.Fatal(err)
		}
	}
}
