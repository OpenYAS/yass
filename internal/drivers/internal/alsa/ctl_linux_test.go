//go:build linux

package alsa

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestLinuxALSAUAPIStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(sndCtlElemID{}); got != 64 {
		t.Fatalf("sizeof(snd_ctl_elem_id) = %d, want 64", got)
	}
	if got := unsafe.Sizeof(sndCtlElemInfo{}); got != 272 {
		t.Fatalf("sizeof(snd_ctl_elem_info) = %d, want 272", got)
	}
	switch runtime.GOARCH {
	case "arm64", "amd64", "riscv64", "loong64", "ppc64", "ppc64le", "mips64", "mips64le", "s390x":
		if got := unsafe.Sizeof(sndCtlElemList{}); got != 80 {
			t.Fatalf("sizeof(snd_ctl_elem_list) = %d, want 80 on 64-bit", got)
		}
		if got := unsafe.Sizeof(sndCtlElemValue{}); got != 1224 {
			t.Fatalf("sizeof(snd_ctl_elem_value) = %d, want 1224 on 64-bit", got)
		}
		if got := unsafe.Sizeof(sndPCMHWParams{}); got != 608 {
			t.Fatalf("sizeof(snd_pcm_hw_params) = %d, want 608 on 64-bit", got)
		}
		if got := unsafe.Sizeof(sndPCMSWParams{}); got != 136 {
			t.Fatalf("sizeof(snd_pcm_sw_params) = %d, want 136 on 64-bit", got)
		}
		if got := unsafe.Sizeof(sndXferi{}); got != 24 {
			t.Fatalf("sizeof(snd_xferi) = %d, want 24 on 64-bit", got)
		}
	case "arm":
		if got := unsafe.Sizeof(sndCtlElemList{}); got != 72 {
			t.Fatalf("sizeof(snd_ctl_elem_list) = %d, want 72 on arm", got)
		}
		if got := unsafe.Sizeof(sndCtlElemValue{}); got != 712 {
			t.Fatalf("sizeof(snd_ctl_elem_value) = %d, want 712 on arm", got)
		}
		if got := unsafe.Sizeof(sndPCMHWParams{}); got != 604 {
			t.Fatalf("sizeof(snd_pcm_hw_params) = %d, want 604 on arm", got)
		}
		if got := unsafe.Sizeof(sndPCMSWParams{}); got != 104 {
			t.Fatalf("sizeof(snd_pcm_sw_params) = %d, want 104 on arm", got)
		}
		if got := unsafe.Sizeof(sndXferi{}); got != 12 {
			t.Fatalf("sizeof(snd_xferi) = %d, want 12 on arm", got)
		}
	}
	if ioctlPCMDrain != ioc(iocNone, 'A', 0x44, 0) {
		t.Fatalf("unexpected ioctlPCMDrain = 0x%x", ioctlPCMDrain)
	}
	if ioctlPCMWriteiFrame != ioc(iocWrite, 'A', 0x50, unsafe.Sizeof(sndXferi{})) {
		t.Fatalf("unexpected ioctlPCMWriteiFrame = 0x%x", ioctlPCMWriteiFrame)
	}
	if ioctlPCMReadiFrame != ioc(iocRead, 'A', 0x51, unsafe.Sizeof(sndXferi{})) {
		t.Fatalf("unexpected ioctlPCMReadiFrame = 0x%x", ioctlPCMReadiFrame)
	}
}

func newTestKernelPCMStream(ctx context.Context, frameSize int) (*kernelPCMStream, *atomic.Int32) {
	var wake [2]int
	if err := syscall.Pipe2(wake[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		panic(err)
	}
	closes := &atomic.Int32{}
	s := &kernelPCMStream{
		ctx:       ctx,
		fd:        100,
		wakeR:     wake[0],
		wakeW:     wake[1],
		path:      "mock:/dev/snd/pcmC0D0p",
		frameSize: frameSize,
		perFrames: 4,
		playback:  true,
		stopWatch: make(chan struct{}),
		watchDone: make(chan struct{}),
		pollFn: func(_, wakeR int, _ int16) {
			if wakeR < 0 {
				return
			}
			pfds := [1]linuxPollFD{{Fd: int32(wakeR), Events: 0x001}}
			ts := syscall.NsecToTimespec(int64(50 * time.Millisecond))
			_, _ = ppollSyscall(uintptr(unsafe.Pointer(&pfds[0])), 1, &ts)
			runtime.KeepAlive(&pfds)
		},
		closeFn: func(fd int) error {
			if fd >= 0 && fd != 100 {
				return syscall.Close(fd)
			}
			if fd == 100 {
				closes.Add(1)
			}
			return nil
		},
	}
	if ctx != nil {
		go func() {
			defer close(s.watchDone)
			select {
			case <-ctx.Done():
				s.wake()
			case <-s.stopWatch:
			}
		}()
	} else {
		close(s.watchDone)
	}
	return s, closes
}

func TestKernelPCMStream_WakeCloseRaceAndWatcherExit(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		ctx, cancel := context.WithCancel(context.Background())
		s, fdCloses := newTestKernelPCMStream(ctx, 4)

		var wg sync.WaitGroup
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.wake()
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cancel()
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Close(); err != nil {
				t.Errorf("Close failed: %v", err)
			}
		}()
		wg.Wait()

		select {
		case <-s.watchDone:
		case <-time.After(time.Second):
			t.Fatal("watcher goroutine leaked after Close")
		}
		if err := s.Close(); err != nil {
			t.Fatalf("second Close failed: %v", err)
		}
		if got := fdCloses.Load(); got != 1 {
			t.Fatalf("expected fd closed exactly once, got %d", got)
		}
	}
}

func TestKernelPCMWriter_PartialFramePreservationAndConcurrentCloseDrain(t *testing.T) {
	s, _ := newTestKernelPCMStream(context.Background(), 4)
	defer s.Close()

	var written bytes.Buffer
	var failBridging atomic.Bool
	var dropped atomic.Bool
	s.ioctlFn = func(fd int, req uintptr, arg uintptr) error {
		switch req {
		case ioctlPCMDrop:
			dropped.Store(true)
			return nil
		case ioctlPCMDrain:
			if dropped.Load() {
				return syscall.EPIPE
			}
			return syscall.EAGAIN
		default:
			return nil
		}
	}
	s.xferFn = func(_ int, req uintptr, buf []byte, xfer *sndXferi) error {
		if req != ioctlPCMWriteiFrame {
			return nil
		}
		if failBridging.Load() {
			return syscall.EIO
		}
		wantBytes := int(xfer.Frames) * s.frameSize
		written.Write(buf[:wantBytes])
		xfer.Result = cLong(xfer.Frames)
		return nil
	}
	w := &kernelPCMWriter{kernelPCMStream: s}
	// 1) Write 2 bytes (half a 4-byte stereo S16_LE frame).
	n, err := w.Write([]byte{0x01, 0x02})
	if err != nil || n != 2 {
		t.Fatalf("partial Write(2) = (%d, %v), want (2, nil)", n, err)
	}
	// 2) Bridging fails before commit -> remBuf (0x01,0x02) must be preserved and Write returns 0, EIO.
	failBridging.Store(true)
	n, err = w.Write([]byte{0x03, 0x04, 0x05, 0x06})
	if !errors.Is(err, syscall.EIO) || n != 0 {
		t.Fatalf("failed bridging Write = (%d, %v), want (0, EIO)", n, err)
	}
	// 3) Retry succeeds -> full frame 0x01..0x04 and second frame 0x05..0x08 written coherently.
	failBridging.Store(false)
	n, err = w.Write([]byte{0x03, 0x04, 0x05, 0x06, 0x07, 0x08})
	if err != nil || n != 6 {
		t.Fatalf("retry Write(6) = (%d, %v), want (6, nil)", n, err)
	}
	wantBytes := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	if !bytes.Equal(written.Bytes(), wantBytes) {
		t.Fatalf("written PCM = %x, want %x", written.Bytes(), wantBytes)
	}

	// 4) Blocked Drain unblocks via wake pipe + ioctlPCMDrop when Close runs concurrently.
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- w.Drain()
	}()
	time.Sleep(25 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatalf("Close during Drain failed: %v", err)
	}
	select {
	case dErr := <-drainDone:
		if dErr != nil && !errors.Is(dErr, io.ErrClosedPipe) {
			t.Fatalf("unexpected Drain error on Close: %v", dErr)
		}
	case <-time.After(time.Second):
		t.Fatal("Drain deadlocked after concurrent Close")
	}
}

func TestKernelPCMWriter_DrainHandlesRemBufSerializationAndCancel(t *testing.T) {
	// 1) Incomplete trailing frame in remBuf must be rejected explicitly (not silently dropped)
	// and preserved until remaining frame bytes are written.
	s1, _ := newTestKernelPCMStream(context.Background(), 4)
	defer s1.Close()

	var written bytes.Buffer
	var drained atomic.Bool
	s1.ioctlFn = func(_ int, req uintptr, _ uintptr) error {
		if req == ioctlPCMDrain {
			drained.Store(true)
		}
		return nil
	}
	s1.xferFn = func(_ int, req uintptr, buf []byte, xfer *sndXferi) error {
		if req == ioctlPCMWriteiFrame {
			n := int(xfer.Frames) * s1.frameSize
			written.Write(buf[:n])
			xfer.Result = cLong(xfer.Frames)
		}
		return nil
	}
	w1 := &kernelPCMWriter{kernelPCMStream: s1}
	if n, err := w1.Write([]byte{0x11, 0x22}); err != nil || n != 2 {
		t.Fatalf("Write(2) = (%d, %v), want (2, nil)", n, err)
	}
	if err := w1.Drain(); err == nil {
		t.Fatal("expected Drain to reject incomplete 2/4-byte frame")
	}
	if drained.Load() {
		t.Fatal("ioctlPCMDrain must not run while incomplete frame sits in remBuf")
	}
	if n, err := w1.Write([]byte{0x33, 0x44}); err != nil || n != 2 {
		t.Fatalf("Write completion(2) = (%d, %v), want (2, nil)", n, err)
	}
	if err := w1.Drain(); err != nil {
		t.Fatalf("Drain after completing frame failed: %v", err)
	}
	if !drained.Load() || !bytes.Equal(written.Bytes(), []byte{0x11, 0x22, 0x33, 0x44}) {
		t.Fatalf("unexpected drained/written state: drained=%v bytes=%x", drained.Load(), written.Bytes())
	}

	// 2) Drain is serialized with in-flight Write via writeMu and unblocks cleanly on ctx cancel.
	ctx2, cancel2 := context.WithCancel(context.Background())
	s2, _ := newTestKernelPCMStream(ctx2, 4)
	defer s2.Close()

	inWrite := make(chan struct{})
	releaseWrite := make(chan struct{})
	var drainCalledDuringWrite atomic.Bool
	var writing atomic.Bool
	s2.xferFn = func(_ int, req uintptr, _ []byte, xfer *sndXferi) error {
		if req == ioctlPCMWriteiFrame {
			writing.Store(true)
			close(inWrite)
			<-releaseWrite
			writing.Store(false)
			xfer.Result = cLong(xfer.Frames)
		}
		return nil
	}
	s2.ioctlFn = func(_ int, req uintptr, _ uintptr) error {
		if req == ioctlPCMDrain {
			if writing.Load() {
				drainCalledDuringWrite.Store(true)
			}
			return syscall.EAGAIN
		}
		return nil
	}
	w2 := &kernelPCMWriter{kernelPCMStream: s2}
	writeDone := make(chan error, 1)
	go func() {
		_, err := w2.Write([]byte{0x01, 0x02, 0x03, 0x04})
		writeDone <- err
	}()
	<-inWrite

	drainDone := make(chan error, 1)
	go func() {
		drainDone <- w2.Drain()
	}()
	time.Sleep(25 * time.Millisecond)
	close(releaseWrite)
	if err := <-writeDone; err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if drainCalledDuringWrite.Load() {
		t.Fatal("Drain entered ioctlPCMDrain concurrently while Write held writeMu")
	}
	cancel2()
	select {
	case err := <-drainDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on Drain cancel, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Drain did not unblock after context cancellation")
	}
}
