package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func samples(values ...int16) []byte {
	b := make([]byte, len(values)*2)
	for i, v := range values {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	return b
}
func TestScaleS16LE(t *testing.T) {
	src := samples(-32768, -1001, -1, 0, 1, 1001, 32767)
	original := append([]byte(nil), src...)
	for _, tc := range []struct {
		gain int
		want []byte
	}{{0, make([]byte, len(src))}, {50, samples(-16384, -500, 0, 0, 0, 500, 16383)}, {100, src}} {
		got, err := ScaleS16LE(src, tc.gain)
		if err != nil || !bytes.Equal(got, tc.want) {
			t.Fatalf("gain %d: %x %v", tc.gain, got, err)
		}
		if len(got) > 0 {
			got[0] ^= 0xff
		}
		if !bytes.Equal(src, original) {
			t.Fatal("caller data mutated")
		}
	}
	if _, err := ScaleS16LE([]byte{1}, 50); err == nil {
		t.Fatal("odd sample accepted")
	}
	for _, gain := range []int{-1, 101} {
		if _, err := ScaleS16LE(src, gain); err == nil {
			t.Fatal("invalid gain accepted")
		}
	}
}

func wavFixture() []byte {
	b := &bytes.Buffer{}
	b.WriteString("RIFF")
	binary.Write(b, binary.LittleEndian, uint32(0))
	b.WriteString("WAVE")
	// Odd-sized ancillary chunk with padding, then a noncanonical chunk order.
	b.WriteString("JUNK")
	binary.Write(b, binary.LittleEndian, uint32(3))
	b.Write([]byte{9, 8, 7, 0})
	b.WriteString("data")
	binary.Write(b, binary.LittleEndian, uint32(4))
	b.Write(samples(-2000, 3000))
	b.WriteString("fmt ")
	binary.Write(b, binary.LittleEndian, uint32(16))
	for _, v := range []uint16{1, 1} {
		binary.Write(b, binary.LittleEndian, v)
	}
	binary.Write(b, binary.LittleEndian, uint32(16000))
	binary.Write(b, binary.LittleEndian, uint32(32000))
	binary.Write(b, binary.LittleEndian, uint16(2))
	binary.Write(b, binary.LittleEndian, uint16(16))
	out := b.Bytes()
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out
}
func TestScaleWAVChunks(t *testing.T) {
	src := wavFixture()
	original := append([]byte(nil), src...)
	got, format, err := ScaleWAV(src, 50)
	if err != nil {
		t.Fatal(err)
	}
	if format != (PCMFormat{16000, 1}) {
		t.Fatalf("format %v", format)
	}
	want := append([]byte(nil), src...)
	copy(want[32:36], samples(-1000, 1500))
	if !bytes.Equal(got, want) || !bytes.Equal(src, original) {
		t.Fatalf("wrong scaling or header mutation: %x", got)
	}
}
func TestScaleWAVRejectsUnsupportedAndTruncated(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func([]byte) []byte
	}{
		{"float", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[44:], 3); return b }},
		{"24bit", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[58:], 24); return b }},
		{"extensible", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[44:], 0xfffe); return b }},
		{"truncated riff", func(b []byte) []byte { return b[:len(b)-1] }},
		{"huge chunk", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[16:], 0xffffffff); return b }},
		{"bad align", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[56:], 4); return b }},
		{"no fmt", func(b []byte) []byte { copy(b[36:], "JUNK"); return b }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ScaleWAV(tc.edit(wavFixture()), 50); err == nil {
				t.Fatal("invalid WAV accepted")
			}
		})
	}
}

func TestGenerateChimeInvalidConfig(t *testing.T) {
	for _, c := range []Chime{{}, {Freq1: 1, Freq2: 1, Samples1: -1}, {Freq1: 1, Freq2: ChimeSampleRate + 1, Samples1: 1}, {Freq1: 1, Freq2: 1, Samples1: int(^uint(0) >> 1)}, {Freq1: -1, Freq2: 1, Samples1: 1}} {
		if got := GenerateChime(c); got != nil {
			t.Fatalf("invalid config %v returned audio", c)
		}
	}
}

func TestScaleWAVRejectsHugeRate(t *testing.T) {
	src := wavFixture()
	binary.LittleEndian.PutUint32(src[48:], 1_000_000_000)
	binary.LittleEndian.PutUint32(src[52:], 2_000_000_000)
	if _, _, err := ScaleWAV(src, 50); err == nil {
		t.Fatal("accepted huge rate with otherwise consistent byte rate")
	}
}

func TestParseWAVHeader(t *testing.T) {
	// 1. Non-WAV data
	if _, _, _, err := ParseWAVHeader([]byte("not a wav")); err == nil {
		t.Fatal("expected error on non-WAV")
	}

	// 2. Standard 16kHz mono WAV from fixture
	src := wavFixture()
	fmtInfo, dataSize, dur, err := ParseWAVHeader(src)
	if err != nil {
		t.Fatalf("ParseWAVHeader error: %v", err)
	}
	if fmtInfo.SampleRate != 16000 || fmtInfo.Channels != 1 {
		t.Fatalf("unexpected format: %+v", fmtInfo)
	}
	if dataSize != 4 {
		t.Fatalf("unexpected data size: %d", dataSize)
	}
	// 4 bytes / (16000 * 2 bytes/sec) = 1/8000 sec = 125 microseconds
	if dur != 125*time.Microsecond {
		t.Fatalf("unexpected duration: %v", dur)
	}

	// 3. 48kHz stereo WAV of 0.5s duration: 48000 * 4 * 0.5 = 96000 bytes
	samplesCount := 24000
	stereoDataSize := samplesCount * 4
	b := &bytes.Buffer{}
	b.WriteString("RIFF")
	binary.Write(b, binary.LittleEndian, uint32(36+stereoDataSize))
	b.WriteString("WAVEfmt ")
	binary.Write(b, binary.LittleEndian, uint32(16))
	binary.Write(b, binary.LittleEndian, uint16(1))     // PCM
	binary.Write(b, binary.LittleEndian, uint16(2))     // 2 ch
	binary.Write(b, binary.LittleEndian, uint32(48000)) // rate
	binary.Write(b, binary.LittleEndian, uint32(192000))
	binary.Write(b, binary.LittleEndian, uint16(4)) // block align
	binary.Write(b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	binary.Write(b, binary.LittleEndian, uint32(stereoDataSize))
	b.Write(make([]byte, stereoDataSize))

	fmtInfo2, dataSize2, dur2, err := ParseWAVHeader(b.Bytes())
	if err != nil {
		t.Fatalf("ParseWAVHeader 48k error: %v", err)
	}
	if fmtInfo2.SampleRate != 48000 || fmtInfo2.Channels != 2 {
		t.Fatalf("unexpected format: %+v", fmtInfo2)
	}
	if dataSize2 != stereoDataSize {
		t.Fatalf("data size mismatch: %d != %d", dataSize2, stereoDataSize)
	}
	if dur2 != 500*time.Millisecond {
		t.Fatalf("expected 500ms, got %v", dur2)
	}
}

func TestExtractWAVPCMAndStripWAVReader(t *testing.T) {
	// Construct a WAV with an odd-sized INFO chunk before data to test alignment & skipping.
	pcmPayload := samples(100, -200, 300, -400)
	var b bytes.Buffer
	infoData := []byte("YASS!") // 5 bytes -> 1 pad byte
	fmtSize := uint32(16)
	riffSize := uint32(4 + 8 + int(fmtSize) + 8 + len(infoData) + 1 + 8 + len(pcmPayload))
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, riffSize)
	b.WriteString("WAVE")
	b.WriteString("fmt ")
	binary.Write(&b, binary.LittleEndian, fmtSize)
	binary.Write(&b, binary.LittleEndian, uint16(1))     // PCM
	binary.Write(&b, binary.LittleEndian, uint16(2))     // 2 ch
	binary.Write(&b, binary.LittleEndian, uint32(48000)) // 48 kHz
	binary.Write(&b, binary.LittleEndian, uint32(48000*4))
	binary.Write(&b, binary.LittleEndian, uint16(4))
	binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("LIST")
	binary.Write(&b, binary.LittleEndian, uint32(len(infoData)))
	b.Write(infoData)
	b.WriteByte(0)
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(len(pcmPayload)))
	b.Write(pcmPayload)
	// Trailing junk after RIFF payload to ensure LimitReader stops at data size.
	b.WriteString("TAIL")

	f1, extracted, err := ExtractWAVPCM(b.Bytes()[:b.Len()-4])
	if err != nil {
		t.Fatalf("ExtractWAVPCM: %v", err)
	}
	if f1.SampleRate != 48000 || f1.Channels != 2 || !bytes.Equal(extracted, pcmPayload) {
		t.Fatalf("unexpected extracted: fmt=%+v data=%x want=%x", f1, extracted, pcmPayload)
	}

	f2, r2, err := StripWAVReader(bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatalf("StripWAVReader: %v", err)
	}
	if f2 != f1 {
		t.Fatalf("format mismatch: %+v vs %+v", f2, f1)
	}
	got2 := make([]byte, 64)
	n, _ := r2.Read(got2)
	if !bytes.Equal(got2[:n], pcmPayload) {
		t.Fatalf("StripWAVReader read %x, want %x", got2[:n], pcmPayload)
	}
}
