package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestParseFormat(t *testing.T) {
	f, err := ParseFormat("audio/x-pcm;rate=16000;channels=2", PCMFormat{})
	if err != nil {
		t.Fatal(err)
	}
	if f.SampleRate != 16000 || f.Channels != 2 {
		t.Fatalf("unexpected: %+v", f)
	}

	// Defaults
	f, err = ParseFormat("", PCMFormat{SampleRate: 8000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	if f.SampleRate != 8000 || f.Channels != 1 {
		t.Fatalf("defaults not honored: %+v", f)
	}

	// Rejections
	for _, bad := range []string{
		"audio/opus",
		"audio/x-pcm;rate=100",
		"audio/x-pcm;rate=999999",
		"audio/x-pcm;channels=5",
		"not a mime type!!!",
	} {
		if _, err := ParseFormat(bad, PCMFormat{}); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestIsWAV(t *testing.T) {
	wav := []byte("RIFF\x24\x08\x00\x00WAVEfmt ")
	if !IsWAV(wav) {
		t.Fatal("expected WAV detection")
	}
	if IsWAV([]byte("RIFX....")) || IsWAV(nil) {
		t.Fatal("false positive")
	}
}

func TestWrapWAV(t *testing.T) {
	// 1. Stereo 48kHz PCM wrapping
	pcmStereo := make([]byte, 48000*4) // 1 second of stereo S16_LE
	for i := range pcmStereo {
		pcmStereo[i] = byte(i & 0xFF)
	}
	wav, err := WrapWAV(pcmStereo, 48000, 2)
	if err != nil {
		t.Fatalf("WrapWAV failed: %v", err)
	}
	if !IsWAV(wav) {
		t.Fatal("expected IsWAV to be true")
	}
	if len(wav) != 44+len(pcmStereo) {
		t.Fatalf("expected length %d, got %d", 44+len(pcmStereo), len(wav))
	}
	if !bytes.Equal(wav[44:], pcmStereo) {
		t.Fatal("payload mismatch")
	}
	fmt, totalData, dur, err := ParseWAVHeader(wav)
	if err != nil {
		t.Fatalf("ParseWAVHeader failed: %v", err)
	}
	if fmt.SampleRate != 48000 || fmt.Channels != 2 {
		t.Fatalf("unexpected format: %+v", fmt)
	}
	if totalData != len(pcmStereo) {
		t.Fatalf("expected data size %d, got %d", len(pcmStereo), totalData)
	}
	if dur.Round(time.Millisecond) != time.Second {
		t.Fatalf("expected 1s duration, got %v", dur)
	}

	// 2. Mono 16kHz PCM wrapping
	pcmMono := make([]byte, 16000*2) // 1 second of mono S16_LE
	wavMono, err := WrapWAV(pcmMono, 16000, 1)
	if err != nil {
		t.Fatalf("WrapWAV mono failed: %v", err)
	}
	fmtMono, totalDataMono, _, err := ParseWAVHeader(wavMono)
	if err != nil {
		t.Fatalf("ParseWAVHeader mono failed: %v", err)
	}
	if fmtMono.SampleRate != 16000 || fmtMono.Channels != 1 || totalDataMono != len(pcmMono) {
		t.Fatalf("unexpected mono format/data: %+v, size %d", fmtMono, totalDataMono)
	}

	// 3. Validation errors
	for _, tc := range []struct {
		name     string
		pcm      []byte
		rate     int
		channels int
	}{
		{"rate too low", make([]byte, 4), MinSampleRate - 1, 1},
		{"rate too high", make([]byte, 4), MaxSampleRate + 1, 1},
		{"zero channels", make([]byte, 4), 48000, 0},
		{"three channels", make([]byte, 6), 48000, 3},
		{"unaligned mono", make([]byte, 3), 48000, 1},
		{"unaligned stereo", make([]byte, 6), 48000, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := WrapWAV(tc.pcm, tc.rate, tc.channels); err == nil {
				t.Fatalf("expected error for case %s, got nil", tc.name)
			}
		})
	}
}

func TestMonoToStereo(t *testing.T) {
	mono := []byte{0x01, 0x00, 0xFF, 0x0F}
	got := MonoToStereo(mono)
	want := []byte{0x01, 0x00, 0x01, 0x00, 0xFF, 0x0F, 0xFF, 0x0F}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %x want %x", got, want)
	}
	if len(MonoToStereo(nil)) != 0 {
		t.Fatal("empty input must give empty output")
	}
}

func TestGenerateChime(t *testing.T) {
	pcm := GenerateChime(ChimeActivation)
	frames := len(pcm) / 4
	wantFrames := ChimeActivation.Samples1 + ChimeActivation.Samples2
	if frames != wantFrames {
		t.Fatalf("expected %d frames, got %d", wantFrames, frames)
	}

	// Every frame must be stereo (left == right).
	for i := 0; i < len(pcm); i += 4 {
		l := binary.LittleEndian.Uint16(pcm[i:])
		r := binary.LittleEndian.Uint16(pcm[i+2:])
		if l != r {
			t.Fatalf("frame %d not stereo: %d != %d", i/4, l, r)
		}
	}
}

func BenchmarkMonoToStereo(b *testing.B) {
	data := make([]byte, 48000*2) // 1 second of 48kHz mono S16_LE
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = MonoToStereo(data)
	}
}

func BenchmarkScaleS16LE(b *testing.B) {
	data := make([]byte, 48000*2*2) // 1 second of 48kHz stereo S16_LE
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = ScaleS16LE(data, 50)
	}
}

func BenchmarkGenerateChime(b *testing.B) {
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = GenerateChime(ChimeActivation)
	}
}
