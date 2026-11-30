//go:build linux

package alsa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/OpenYAS/yass/pkg/hal"
)

// Linux _IOC encoding helpers (universal across arm/arm64/x86).
const (
	iocNone  uintptr = 0
	iocWrite uintptr = 1
	iocRead  uintptr = 2

	sndCtlElemTypeBoolean = 1
	sndCtlElemTypeInteger = 2

	sndPCMFormatS16LE        = 2
	sndPCMAccessRWInterleave = 3

	sndPCMHWParamAccess     = 0
	sndPCMHWParamFormat     = 1
	sndPCMHWParamSubformat  = 2
	sndPCMHWParamFirstMask  = 0
	sndPCMHWParamFirstIntv  = 8
	sndPCMHWParamChannels   = 10
	sndPCMHWParamRate       = 11
	sndPCMHWParamPeriodSize = 13
	sndPCMHWParamPeriods    = 15
	sndPCMHWParamBufferSize = 17
)

func ioc(dir, typ, nr, size uintptr) uintptr {
	return (dir << 30) | (size << 16) | (typ << 8) | nr
}

func unsafePointer(ts *syscall.Timespec) unsafe.Pointer {
	return unsafe.Pointer(ts)
}

type sndCtlElemID struct {
	NumID     uint32
	Iface     int32
	Device    uint32
	Subdevice uint32
	Name      [44]byte
	Index     uint32
}

type sndCtlElemList struct {
	Offset   uint32
	Space    uint32
	Used     uint32
	Count    uint32
	Pids     uintptr
	Reserved [50]byte
}

type sndCtlElemInfo struct {
	ID       sndCtlElemID
	Type     int32
	Access   uint32
	Count    uint32
	Owner    int32
	Value    [128]byte
	Dimen    [4]uint16
	Reserved [56]byte
}

type sndCtlElemValue struct {
	ID       sndCtlElemID
	Indirect uint32
	_        [ctlElemValPad]byte
	Value    [ctlElemValBytes]byte
	Reserved [128]byte
}

type sndMask struct {
	Bits [8]uint32
}

type sndInterval struct {
	Min   uint32
	Max   uint32
	Flags uint32
}

type sndPCMHWParams struct {
	Flags     uint32
	Masks     [8]sndMask
	Intervals [21]sndInterval
	RMask     uint32
	CMask     uint32
	Info      uint32
	MSBits    uint32
	RateNum   uint32
	RateDen   uint32
	FifoSize  cULong
	Reserved  [64]byte
}

type sndXferi struct {
	Result cLong
	Buf    uintptr
	Frames cULong
}

type linuxPollFD struct {
	Fd      int32
	Events  int16
	Revents int16
}

var (
	ioctlCtlElemList  = ioc(iocRead|iocWrite, 'U', 0x10, unsafe.Sizeof(sndCtlElemList{}))
	ioctlCtlElemInfo  = ioc(iocRead|iocWrite, 'U', 0x11, unsafe.Sizeof(sndCtlElemInfo{}))
	ioctlCtlElemRead  = ioc(iocRead|iocWrite, 'U', 0x12, unsafe.Sizeof(sndCtlElemValue{}))
	ioctlCtlElemWrite = ioc(iocRead|iocWrite, 'U', 0x13, unsafe.Sizeof(sndCtlElemValue{}))

	ioctlPCMPVersion    = ioc(iocRead, 'A', 0x00, 4)
	ioctlPCMHWRefine    = ioc(iocRead|iocWrite, 'A', 0x10, unsafe.Sizeof(sndPCMHWParams{}))
	ioctlPCMHWParams    = ioc(iocRead|iocWrite, 'A', 0x11, unsafe.Sizeof(sndPCMHWParams{}))
	ioctlPCMSWParams    = ioc(iocRead|iocWrite, 'A', 0x13, unsafe.Sizeof(sndPCMSWParams{}))
	ioctlPCMPrepare     = ioc(iocNone, 'A', 0x40, 0)
	ioctlPCMStart       = ioc(iocNone, 'A', 0x42, 0)
	ioctlPCMDrop        = ioc(iocNone, 'A', 0x43, 0)
	ioctlPCMDrain       = ioc(iocNone, 'A', 0x44, 0)
	ioctlPCMWriteiFrame = ioc(iocWrite, 'A', 0x50, unsafe.Sizeof(sndXferi{}))
	ioctlPCMReadiFrame  = ioc(iocRead, 'A', 0x51, unsafe.Sizeof(sndXferi{}))
)

type ctlMeta struct {
	numID uint32
	typ   int32
	count uint32
	min   int64
	max   int64
}

type linuxKernelMixer struct {
	mu       sync.Mutex
	fd       int
	closed   bool
	controls map[string]ctlMeta
}

func openKernelMixer(path string) (KernelMixer, error) {
	if path == "" {
		return nil, hal.ErrUnsupported
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	m := &linuxKernelMixer{
		fd:       fd,
		controls: make(map[string]ctlMeta),
	}
	if err := m.refresh(); err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	return m, nil
}

func ioctlCall(fd int, req, arg uintptr) error {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, arg)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return errno
		}
		return nil
	}
}

func (m *linuxKernelMixer) refresh() error {
	var list sndCtlElemList
	if err := ioctlCall(m.fd, ioctlCtlElemList, uintptr(unsafe.Pointer(&list))); err != nil {
		return fmt.Errorf("SNDRV_CTL_IOCTL_ELEM_LIST count: %w", err)
	}
	if list.Count == 0 {
		return nil
	}
	ids := make([]sndCtlElemID, list.Count)
	list.Offset = 0
	list.Space = list.Count
	list.Pids = uintptr(unsafe.Pointer(&ids[0]))
	err := ioctlCall(m.fd, ioctlCtlElemList, uintptr(unsafe.Pointer(&list)))
	runtime.KeepAlive(ids)
	if err != nil {
		return fmt.Errorf("SNDRV_CTL_IOCTL_ELEM_LIST fetch: %w", err)
	}

	m.controls = make(map[string]ctlMeta, list.Used)
	for i := uint32(0); i < list.Used && int(i) < len(ids); i++ {
		var info sndCtlElemInfo
		info.ID = ids[i]
		if err := ioctlCall(m.fd, ioctlCtlElemInfo, uintptr(unsafe.Pointer(&info))); err != nil {
			continue
		}
		rawName := info.ID.Name[:]
		if nul := bytes.IndexByte(rawName, 0); nul >= 0 {
			rawName = rawName[:nul]
		}
		meta := ctlMeta{
			numID: info.ID.NumID,
			typ:   info.Type,
			count: info.Count,
		}
		stepSize := int(unsafe.Sizeof(cLong(0)))
		switch info.Type {
		case sndCtlElemTypeBoolean:
			meta.min = 0
			meta.max = 1
		case sndCtlElemTypeInteger:
			meta.min = getCLong(info.Value[0:])
			meta.max = getCLong(info.Value[stepSize:])
		}
		m.controls[string(rawName)] = meta
	}
	return nil
}

func (m *linuxKernelMixer) HasControl(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	_, ok := m.controls[name]
	return ok
}

func (m *linuxKernelMixer) readMetaLocked(name string) (ctlMeta, int64, error) {
	if m.closed {
		return ctlMeta{}, 0, hal.ErrUnavailable
	}
	meta, ok := m.controls[name]
	if !ok {
		return ctlMeta{}, 0, fmt.Errorf("control %q: %w", name, os.ErrNotExist)
	}
	if meta.count == 0 {
		return ctlMeta{}, 0, fmt.Errorf("control %q has zero values", name)
	}
	var val sndCtlElemValue
	val.ID.NumID = meta.numID
	if err := ioctlCall(m.fd, ioctlCtlElemRead, uintptr(unsafe.Pointer(&val))); err != nil {
		return ctlMeta{}, 0, fmt.Errorf("read %q: %w", name, err)
	}
	return meta, getCLong(val.Value[0:]), nil
}

func (m *linuxKernelMixer) writeAllLocked(name string, target int64) error {
	if m.closed {
		return hal.ErrUnavailable
	}
	meta, ok := m.controls[name]
	if !ok {
		return fmt.Errorf("control %q: %w", name, os.ErrNotExist)
	}
	if meta.typ == sndCtlElemTypeBoolean || meta.typ == sndCtlElemTypeInteger {
		lo, hi := meta.min, meta.max
		if lo > hi {
			lo, hi = hi, lo
		}
		if target < lo {
			target = lo
		} else if target > hi {
			target = hi
		}
	}
	var val sndCtlElemValue
	val.ID.NumID = meta.numID
	if err := ioctlCall(m.fd, ioctlCtlElemRead, uintptr(unsafe.Pointer(&val))); err != nil {
		return fmt.Errorf("read %q: %w", name, err)
	}
	stride := int(unsafe.Sizeof(cLong(0)))
	n := int(meta.count)
	if n > 128 {
		n = 128
	}
	for i := 0; i < n; i++ {
		putCLong(val.Value[i*stride:], target)
	}
	if err := ioctlCall(m.fd, ioctlCtlElemWrite, uintptr(unsafe.Pointer(&val))); err != nil {
		return fmt.Errorf("write %q=%d: %w", name, target, err)
	}
	return nil
}

func (m *linuxKernelMixer) GetVolumePercent(controls []string) (int, error) {
	if len(controls) == 0 {
		return 0, hal.ErrUnsupported
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	meta, raw, err := m.readMetaLocked(controls[0])
	if err != nil {
		return 0, err
	}
	return rawToPercent(raw, meta.min, meta.max), nil
}

func (m *linuxKernelMixer) SetVolumePercent(controls []string, percent int) error {
	if len(controls) == 0 {
		return hal.ErrUnsupported
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pct := clampPercent(percent)
	var errs []error
	for _, name := range controls {
		meta, ok := m.controls[name]
		if !ok {
			errs = append(errs, fmt.Errorf("control %q: %w", name, os.ErrNotExist))
			continue
		}
		raw := percentToRaw(pct, meta.min, meta.max)
		if err := m.writeAllLocked(name, raw); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *linuxKernelMixer) GetMuted(controls []string, inverted bool) (bool, error) {
	if len(controls) == 0 {
		return false, hal.ErrUnsupported
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mutedCount := 0
	unmutedCount := 0
	for _, name := range controls {
		_, raw, err := m.readMetaLocked(name)
		if err != nil {
			return false, err
		}
		on := raw != 0
		isMuted := !on
		if inverted {
			isMuted = on
		}
		if isMuted {
			mutedCount++
		} else {
			unmutedCount++
		}
	}
	if mutedCount > 0 && unmutedCount > 0 {
		return false, fmt.Errorf("%w: %d of %d controls muted", hal.ErrMutePartial, mutedCount, len(controls))
	}
	return mutedCount == len(controls), nil
}

func (m *linuxKernelMixer) SetMuted(controls []string, inverted, muted bool) error {
	if len(controls) == 0 {
		return hal.ErrUnsupported
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	target := int64(0)
	if inverted {
		if muted {
			target = 1
		}
	} else if !muted {
		target = 1
	}
	var errs []error
	for _, name := range controls {
		if err := m.writeAllLocked(name, target); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *linuxKernelMixer) GetInt(name string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, raw, err := m.readMetaLocked(name)
	return raw, err
}

func (m *linuxKernelMixer) SetInt(name string, val int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeAllLocked(name, val)
}

func (m *linuxKernelMixer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	return syscall.Close(m.fd)
}

// --- Direct Linux /dev/snd/pcmC*D*c ioctl capture ---

func openKernelPCMDevice(ctx context.Context, cfg DirectPCMConfig, playback bool) (*kernelPCMStream, error) {
	if cfg.Path == "" {
		return nil, hal.ErrUnsupported
	}
	if cfg.Rate <= 0 || cfg.Channels <= 0 || cfg.Channels > 128 {
		return nil, fmt.Errorf("invalid direct PCM format %d Hz/%d ch", cfg.Rate, cfg.Channels)
	}
	periodFrames := cfg.PeriodFrames
	if periodFrames <= 0 {
		periodFrames = 1024
	}
	periods := cfg.Periods
	if periods <= 0 {
		periods = 4
	}

	fallbackFlag := syscall.O_RDONLY
	if playback {
		fallbackFlag = syscall.O_WRONLY
	}
	fd, err := syscall.Open(cfg.Path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.EBUSY) {
			return nil, fmt.Errorf("%s: %w", cfg.Path, hal.ErrBusy)
		}
		if !errors.Is(err, syscall.EAGAIN) {
			fd2, err2 := syscall.Open(cfg.Path, fallbackFlag|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			if err2 == nil {
				fd = fd2
				err = nil
			} else if errors.Is(err2, syscall.EBUSY) {
				return nil, fmt.Errorf("%s: %w", cfg.Path, hal.ErrBusy)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", cfg.Path, err)
		}
	}

	cleanup := true
	defer func() {
		if cleanup {
			_ = syscall.Close(fd)
		}
	}()

	var proto uint32 = 0x0002000e // SNDRV_PROTOCOL_VERSION(2, 0, 14) fallback
	if err := ioctlCall(fd, ioctlPCMPVersion, uintptr(unsafe.Pointer(&proto))); err != nil {
		proto = 0x0002000e
	}

	var hw sndPCMHWParams
	hw.RMask = ^uint32(0)
	hw.Info = ^uint32(0)
	for i := range hw.Masks {
		for j := range hw.Masks[i].Bits {
			hw.Masks[i].Bits[j] = ^uint32(0)
		}
	}
	for i := range hw.Intervals {
		hw.Intervals[i].Min = 0
		hw.Intervals[i].Max = ^uint32(0)
	}
	setMaskBit := func(param, bit int) {
		m := &hw.Masks[param-sndPCMHWParamFirstMask]
		m.Bits = [8]uint32{}
		m.Bits[bit>>5] |= 1 << (uint(bit) & 31)
	}
	setInterval := func(param int, minV, maxV uint32) {
		iv := &hw.Intervals[param-sndPCMHWParamFirstIntv]
		iv.Min = minV
		iv.Max = maxV
		if minV == maxV {
			iv.Flags = 4 // SNDRV_PCM_INTERVAL integer=1 (bit 2: openmin=0,openmax=0,integer=1)
		} else {
			iv.Flags = 0
		}
	}
	getInterval := func(param int) sndInterval {
		return hw.Intervals[param-sndPCMHWParamFirstIntv]
	}

	setMaskBit(sndPCMHWParamAccess, sndPCMAccessRWInterleave)
	setMaskBit(sndPCMHWParamFormat, sndPCMFormatS16LE)
	setMaskBit(sndPCMHWParamSubformat, 0)
	setInterval(sndPCMHWParamChannels, uint32(cfg.Channels), uint32(cfg.Channels))
	setInterval(sndPCMHWParamRate, uint32(cfg.Rate), uint32(cfg.Rate))

	clampU32 := func(v, lo, hi uint32) uint32 {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}

	if err := ioctlCall(fd, ioctlPCMHWRefine, uintptr(unsafe.Pointer(&hw))); err == nil {
		piv := getInterval(sndPCMHWParamPeriodSize)
		niv := getInterval(sndPCMHWParamPeriods)
		pSz := clampU32(uint32(periodFrames), piv.Min, piv.Max)
		pCnt := clampU32(uint32(periods), niv.Min, niv.Max)
		setInterval(sndPCMHWParamPeriodSize, pSz, pSz)
		setInterval(sndPCMHWParamPeriods, pCnt, pCnt)
	} else {
		setInterval(sndPCMHWParamPeriodSize, uint32(periodFrames), uint32(periodFrames))
		setInterval(sndPCMHWParamPeriods, uint32(periods), uint32(periods))
	}

	if err := ioctlCall(fd, ioctlPCMHWParams, uintptr(unsafe.Pointer(&hw))); err != nil {
		return nil, fmt.Errorf("PCM HW_PARAMS on %s: %w", cfg.Path, err)
	}

	actualPer := getInterval(sndPCMHWParamPeriodSize).Min
	actualBuf := getInterval(sndPCMHWParamBufferSize).Min
	if actualPer == 0 {
		actualPer = uint32(periodFrames)
	}
	if actualBuf < actualPer {
		actualBuf = actualPer * uint32(periods)
	}

	startThresh := cULong(1)
	if playback {
		startThresh = cULong(actualPer)
	}
	sw := sndPCMSWParams{
		Proto:          proto,
		PeriodStep:     1,
		AvailMin:       cULong(actualPer),
		XferAlign:      1,
		StartThreshold: startThresh,
		StopThreshold:  cULong(actualBuf),
	}
	if err := ioctlCall(fd, ioctlPCMSWParams, uintptr(unsafe.Pointer(&sw))); err != nil {
		return nil, fmt.Errorf("PCM SW_PARAMS on %s: %w", cfg.Path, err)
	}
	if err := ioctlCall(fd, ioctlPCMPrepare, 0); err != nil {
		return nil, fmt.Errorf("PCM PREPARE on %s: %w", cfg.Path, err)
	}
	if !playback {
		if err := ioctlCall(fd, ioctlPCMStart, 0); err != nil {
			return nil, fmt.Errorf("PCM START on %s: %w", cfg.Path, err)
		}
	}

	var wake [2]int
	if err := syscall.Pipe2(wake[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		return nil, fmt.Errorf("create PCM wake pipe: %w", err)
	}

	cleanup = false
	s := &kernelPCMStream{
		ctx:       ctx,
		fd:        fd,
		wakeR:     wake[0],
		wakeW:     wake[1],
		path:      cfg.Path,
		frameSize: cfg.Channels * 2,
		perFrames: int(actualPer),
		playback:  playback,
		stopWatch: make(chan struct{}),
		watchDone: make(chan struct{}),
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
	return s, nil
}

func openKernelPCM(ctx context.Context, cfg DirectPCMConfig) (io.ReadCloser, error) {
	s, err := openKernelPCMDevice(ctx, cfg, false)
	if err != nil {
		return nil, err
	}
	return &kernelPCMReader{kernelPCMStream: s}, nil
}

func openKernelPlayback(ctx context.Context, cfg DirectPCMConfig) (io.WriteCloser, error) {
	s, err := openKernelPCMDevice(ctx, cfg, true)
	if err != nil {
		return nil, err
	}
	return &kernelPCMWriter{kernelPCMStream: s}, nil
}

var ioctlPCMResume = ioc(iocNone, 'A', 0x47, 0)

type kernelPCMStream struct {
	ctx       context.Context
	fd        int
	wakeR     int
	wakeW     int
	path      string
	frameSize int
	perFrames int
	playback  bool

	stopWatch chan struct{}
	watchDone chan struct{}

	// Optional seams for hardware-free unit testing on Linux hosts.
	ioctlFn func(fd int, req uintptr, arg uintptr) error
	xferFn  func(fd int, req uintptr, buf []byte, xfer *sndXferi) error
	pollFn  func(fd, wakeR int, events int16)
	closeFn func(fd int) error

	wakeMu sync.Mutex
	mu     sync.Mutex
	closed bool
	inIO   sync.WaitGroup
}

func (s *kernelPCMStream) doIoctl(fd int, req uintptr, arg uintptr) error {
	if s.ioctlFn != nil {
		return s.ioctlFn(fd, req, arg)
	}
	return ioctlCall(fd, req, arg)
}

func (s *kernelPCMStream) doXfer(fd int, req uintptr, buf []byte, xfer *sndXferi) error {
	if s.xferFn != nil {
		return s.xferFn(fd, req, buf, xfer)
	}
	err := ioctlCall(fd, req, uintptr(unsafe.Pointer(xfer)))
	runtime.KeepAlive(buf)
	runtime.KeepAlive(xfer)
	return err
}

func (s *kernelPCMStream) wake() {
	if s.isClosed() {
		return
	}
	s.wakeMu.Lock()
	w := s.wakeW
	if w >= 0 {
		var b [1]byte
		_, _ = syscall.Write(w, b[:])
	}
	s.wakeMu.Unlock()
}

func (s *kernelPCMStream) isClosed() bool {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	return closed
}

func (s *kernelPCMStream) beginIO() (fd, wakeR int, ok bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return -1, -1, false
	}
	s.inIO.Add(1)
	fd = s.fd
	wakeR = s.wakeR
	s.mu.Unlock()
	return fd, wakeR, true
}

func (s *kernelPCMStream) waitPoll(fd, wakeR int, events int16) {
	if s.pollFn != nil {
		s.pollFn(fd, wakeR, events)
		return
	}
	const pollIn = 0x001
	pfds := [2]linuxPollFD{
		{Fd: int32(fd), Events: events},
		{Fd: int32(wakeR), Events: pollIn},
	}
	ts := syscall.NsecToTimespec(int64(50 * time.Millisecond))
	_, _ = ppollSyscall(uintptr(unsafe.Pointer(&pfds[0])), 2, &ts)
	runtime.KeepAlive(&pfds)
}

func (s *kernelPCMStream) recoverPCM(fd int, resume, start bool) error {
	if resume {
		if resumeErr := s.doIoctl(fd, ioctlPCMResume, 0); resumeErr == nil {
			return nil
		}
	}
	if err := s.doIoctl(fd, ioctlPCMPrepare, 0); err != nil {
		return err
	}
	if start {
		_ = s.doIoctl(fd, ioctlPCMStart, 0)
	}
	return nil
}

func (s *kernelPCMStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	fd := s.fd
	wakeR := s.wakeR
	s.wakeR = -1
	stopWatch := s.stopWatch
	s.mu.Unlock()

	if stopWatch != nil {
		close(stopWatch)
	}
	s.wakeMu.Lock()
	if s.wakeW >= 0 {
		var b [1]byte
		_, _ = syscall.Write(s.wakeW, b[:])
	}
	s.wakeMu.Unlock()

	_ = s.doIoctl(fd, ioctlPCMDrop, 0)
	// Wait for active Read/Write/Drain calls and the context watcher goroutine
	// to finish before closing any descriptors, preventing post-close fd reuse writes.
	s.inIO.Wait()
	if s.watchDone != nil {
		<-s.watchDone
	}

	closeFD := s.closeFn
	if closeFD == nil {
		closeFD = syscall.Close
	}
	var err error
	if fd >= 0 {
		err = closeFD(fd)
	}
	if wakeR >= 0 {
		_ = closeFD(wakeR)
	}
	s.wakeMu.Lock()
	wakeW := s.wakeW
	s.wakeW = -1
	if wakeW >= 0 {
		_ = closeFD(wakeW)
	}
	s.wakeMu.Unlock()
	return err
}

type kernelPCMReader struct {
	*kernelPCMStream
}

func (r *kernelPCMReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.frameSize <= 0 {
		return 0, fmt.Errorf("%s: invalid PCM frame size %d", r.path, r.frameSize)
	}
	if len(p) < r.frameSize {
		return 0, fmt.Errorf("%s: buffer smaller than one %d-byte PCM frame", r.path, r.frameSize)
	}
	fd, wakeR, ok := r.beginIO()
	if !ok {
		return 0, io.EOF
	}
	defer r.inIO.Done()

	framesReq := len(p) / r.frameSize
	const pollIn = 0x001

	for {
		if r.isClosed() {
			return 0, io.EOF
		}
		if r.ctx != nil && r.ctx.Err() != nil {
			return 0, r.ctx.Err()
		}

		var xfer sndXferi
		xfer.Buf = uintptr(unsafe.Pointer(&p[0]))
		xfer.Frames = cULong(framesReq)
		err := r.doXfer(fd, ioctlPCMReadiFrame, p, &xfer)
		runtime.KeepAlive(p)
		if err == nil {
			if xfer.Result > 0 {
				return int(xfer.Result) * r.frameSize, nil
			}
			continue
		}
		if errors.Is(err, syscall.EAGAIN) {
			r.waitPoll(fd, wakeR, pollIn)
			continue
		}
		if errors.Is(err, syscall.ESTRPIPE) {
			if err2 := r.recoverPCM(fd, true, true); err2 != nil {
				return 0, err2
			}
			continue
		}
		if errors.Is(err, syscall.EPIPE) {
			if err2 := r.recoverPCM(fd, false, true); err2 != nil {
				return 0, err2
			}
			continue
		}
		if r.isClosed() {
			return 0, io.EOF
		}
		return 0, err
	}
}

type kernelPCMWriter struct {
	*kernelPCMStream
	writeMu sync.Mutex
	remBuf  [256]byte
	remLen  int
}

func (w *kernelPCMWriter) writeAligned(fd, wakeR int, p []byte) (int, error) {
	const pollOut = 0x004
	offset := 0
	for offset < len(p) {
		if w.isClosed() {
			return offset, io.ErrClosedPipe
		}
		if w.ctx != nil && w.ctx.Err() != nil {
			return offset, w.ctx.Err()
		}
		framesReq := (len(p) - offset) / w.frameSize
		if framesReq <= 0 {
			break
		}
		var xfer sndXferi
		xfer.Buf = uintptr(unsafe.Pointer(&p[offset]))
		xfer.Frames = cULong(framesReq)
		err := w.doXfer(fd, ioctlPCMWriteiFrame, p[offset:], &xfer)
		runtime.KeepAlive(p)
		if err == nil {
			if xfer.Result > 0 {
				offset += int(xfer.Result) * w.frameSize
				continue
			}
			w.waitPoll(fd, wakeR, pollOut)
			continue
		}
		if errors.Is(err, syscall.EAGAIN) {
			w.waitPoll(fd, wakeR, pollOut)
			continue
		}
		if errors.Is(err, syscall.ESTRPIPE) {
			if err2 := w.recoverPCM(fd, true, false); err2 != nil {
				return offset, err2
			}
			continue
		}
		if errors.Is(err, syscall.EPIPE) {
			if err2 := w.recoverPCM(fd, false, false); err2 != nil {
				return offset, err2
			}
			continue
		}
		if w.isClosed() {
			return offset, io.ErrClosedPipe
		}
		return offset, err
	}
	return offset, nil
}

func (w *kernelPCMWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.frameSize <= 0 || w.frameSize > len(w.remBuf) {
		return 0, fmt.Errorf("%s: invalid PCM frame size %d", w.path, w.frameSize)
	}
	fd, wakeR, ok := w.beginIO()
	if !ok {
		return 0, io.ErrClosedPipe
	}
	defer w.inIO.Done()

	w.writeMu.Lock()
	defer w.writeMu.Unlock()

	consumed := 0
	if w.remLen > 0 {
		prevRem := w.remLen
		n := copy(w.remBuf[w.remLen:w.frameSize], p)
		w.remLen += n
		if w.remLen < w.frameSize {
			return len(p), nil
		}
		if _, err := w.writeAligned(fd, wakeR, w.remBuf[:w.frameSize]); err != nil {
			// Restore previous trailing bytes so the returned 0 byte count stays
			// consistent with nothing from p having been written to kernel PCM.
			w.remLen = prevRem
			return 0, err
		}
		w.remLen = 0
		consumed = n
		p = p[consumed:]
	}

	tail := len(p) % w.frameSize
	aligned := len(p) - tail
	if aligned > 0 {
		wrote, err := w.writeAligned(fd, wakeR, p[:aligned])
		if err != nil {
			return consumed + wrote, err
		}
		consumed += wrote
	}
	if tail > 0 {
		copy(w.remBuf[:tail], p[aligned:])
		w.remLen = tail
		consumed += tail
	}
	return consumed, nil
}

// Drain waits until queued playback frames finish draining or ctx cancels.
// It serializes with Write via writeMu and rejects incomplete trailing PCM
// frames instead of silently discarding partial remBuf bytes.
func (w *kernelPCMWriter) Drain() error {
	fd, wakeR, ok := w.beginIO()
	if !ok {
		return io.ErrClosedPipe
	}
	defer w.inIO.Done()

	w.writeMu.Lock()
	defer w.writeMu.Unlock()

	if w.isClosed() {
		return io.ErrClosedPipe
	}
	if w.ctx != nil && w.ctx.Err() != nil {
		return w.ctx.Err()
	}
	if w.remLen < 0 || (w.frameSize > 0 && w.remLen >= w.frameSize) {
		return fmt.Errorf("%s: invalid buffered PCM tail %d/%d", w.path, w.remLen, w.frameSize)
	}
	if w.remLen > 0 {
		return fmt.Errorf("%s: incomplete trailing PCM frame on drain (%d of %d bytes)", w.path, w.remLen, w.frameSize)
	}

	const pollOut = 0x004
	for {
		if w.isClosed() {
			return io.ErrClosedPipe
		}
		if w.ctx != nil && w.ctx.Err() != nil {
			return w.ctx.Err()
		}
		err := w.doIoctl(fd, ioctlPCMDrain, 0)
		if err == nil || errors.Is(err, syscall.EPIPE) {
			return nil
		}
		if errors.Is(err, syscall.EAGAIN) {
			w.waitPoll(fd, wakeR, pollOut)
			continue
		}
		if errors.Is(err, syscall.ESTRPIPE) {
			if err2 := w.recoverPCM(fd, true, false); err2 != nil {
				return err2
			}
			continue
		}
		if w.isClosed() {
			return io.ErrClosedPipe
		}
		return err
	}
}
