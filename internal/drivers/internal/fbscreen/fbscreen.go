// Package fbscreen drives Linux kernel framebuffer LED dot-matrix displays
// discovered via /sys/class/graphics/fb*/name (e.g. "YNDX LED screen"
// 21x12 on Station 3 and 25x16 on Station Max).
package fbscreen

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

const (
	defaultGraphicsRoot = "/sys/class/graphics"
	// DefaultScreenName is exported by gowin_led_device / YNDX dot-matrix panels.
	DefaultScreenName = "YNDX LED screen"
)

// Info describes the active geometry and pixel layout queried from FBIOGET_*SCREENINFO.
type Info struct {
	ID           string
	Width        int
	Height       int
	XOffset      uint32
	YOffset      uint32
	BitsPerPixel int
	LineLength   int
	RedOffset    int
	GreenOffset  int
	BlueOffset   int
}

// Config configures a dot-matrix framebuffer display controller.
type Config struct {
	SysfsGraphicsRoot string
	DevRoots          []string
	MatchName         string
	Color             [3]uint8
	// RefreshInterval periodically re-writes non-blank frames (required by
	// panels whose FPGA controller shifts frames out after ~66 ms, e.g. Orion).
	RefreshInterval time.Duration

	// Test hooks.
	Probe       func() (devPath string, info Info, ok bool)
	WriteFrame  func(devPath string, frame []byte) error
	UnblankFunc func(devPath string) error
}

// Screen implements hal.DisplayController over a Linux dot-matrix framebuffer.
type Screen struct {
	lg  *log.Logger
	cfg Config

	opsMu      sync.Mutex // serializes SetText / Clear / Close worker lifecycle transitions
	mu         sync.Mutex
	closed     bool
	active     bool
	devPath    string
	info       Info
	lastFrame  []byte
	stopTick   chan struct{}
	tickDoneCh chan struct{}
}

// New builds a Screen display controller. Hardware probing is deferred until
// IsAvailable / SetText / Clear so construction stays side-effect free.
func New(lg *log.Logger, cfg Config) *Screen {
	if lg == nil {
		lg = log.Default()
	}
	if cfg.SysfsGraphicsRoot == "" {
		cfg.SysfsGraphicsRoot = defaultGraphicsRoot
	}
	if len(cfg.DevRoots) == 0 {
		cfg.DevRoots = []string{"/dev", "/dev/graphics"}
	}
	if cfg.MatchName == "" {
		cfg.MatchName = DefaultScreenName
	}
	if cfg.Color == ([3]uint8{}) {
		cfg.Color = [3]uint8{255, 255, 255}
	}
	return &Screen{lg: lg, cfg: cfg}
}

func (s *Screen) discoverLocked() (string, Info, bool) {
	if s.cfg.Probe != nil {
		return s.cfg.Probe()
	}
	entries, err := os.ReadDir(s.cfg.SysfsGraphicsRoot)
	if err != nil {
		return "", Info{}, false
	}
	type fbCand struct {
		idx     int
		fbName  string
		devPath string
	}
	var cands []fbCand
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "fb") {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimPrefix(name, "fb"))
		if err != nil || idx < 0 {
			continue
		}
		rawName, err := os.ReadFile(filepath.Join(s.cfg.SysfsGraphicsRoot, name, "name"))
		if err != nil || strings.TrimSpace(string(rawName)) != s.cfg.MatchName {
			continue
		}
		for _, root := range s.cfg.DevRoots {
			candPath := filepath.Join(root, name)
			if _, statErr := os.Stat(candPath); statErr == nil {
				cands = append(cands, fbCand{idx: idx, fbName: name, devPath: candPath})
				break
			}
		}
	}
	if len(cands) == 0 {
		return "", Info{}, false
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].idx < cands[j].idx })
	devPath := cands[0].devPath
	info, err := queryFBInfo(devPath)
	if err != nil || info.Width <= 0 || info.Height <= 0 {
		return "", Info{}, false
	}
	return devPath, info, true
}

func (s *Screen) ensureLocked() (string, Info, bool) {
	if s.closed {
		return "", Info{}, false
	}
	if s.devPath != "" && s.info.Width > 0 && s.info.Height > 0 {
		return s.devPath, s.info, true
	}
	path, info, ok := s.discoverLocked()
	if !ok {
		return "", Info{}, false
	}
	s.devPath = path
	s.info = info
	if s.cfg.UnblankFunc != nil {
		_ = s.cfg.UnblankFunc(path)
	} else {
		_ = unblankFB(path)
	}
	return path, info, true
}

// IsAvailable reports whether the matched kernel framebuffer device is present.
func (s *Screen) IsAvailable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	_, _, ok := s.discoverLocked()
	return ok
}

// DisplayInfo reports framebuffer matrix kind and pixel dimensions without
// opening or unblanking the framebuffer device.
func (s *Screen) DisplayInfo() hal.DisplayInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return hal.DisplayInfo{Kind: "fb-matrix"}
	}
	if s.devPath != "" && s.info.Width > 0 && s.info.Height > 0 {
		return hal.DisplayInfo{
			Available: true,
			Kind:      "fb-matrix",
			Width:     s.info.Width,
			Height:    s.info.Height,
		}
	}
	_, info, ok := s.discoverLocked()
	if !ok {
		return hal.DisplayInfo{Kind: "fb-matrix"}
	}
	return hal.DisplayInfo{
		Available: true,
		Kind:      "fb-matrix",
		Width:     info.Width,
		Height:    info.Height,
	}
}

func (s *Screen) stopRefreshAndWaitLocked() {
	s.mu.Lock()
	stopCh := s.stopTick
	doneCh := s.tickDoneCh
	s.stopTick = nil
	s.tickDoneCh = nil
	s.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (s *Screen) writeFrame(devPath string, frame []byte) error {
	if s.cfg.WriteFrame != nil {
		return s.cfg.WriteFrame(devPath, frame)
	}
	return writeFBFrame(devPath, frame)
}

// SetText renders centered ASCII/time/temperature text into the framebuffer.
func (s *Screen) SetText(text string) error {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()

	s.stopRefreshAndWaitLocked()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return hal.ErrUnavailable
	}
	devPath, info, ok := s.ensureLocked()
	if !ok {
		s.mu.Unlock()
		return hal.ErrUnavailable
	}
	frame := RenderTextFrame(info, text, s.cfg.Color)
	s.mu.Unlock()

	if err := s.writeFrame(devPath, frame); err != nil {
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return hal.ErrUnavailable
	}
	s.active = true
	s.lastFrame = frame
	if strings.TrimSpace(text) != "" && s.cfg.RefreshInterval > 0 {
		stopCh := make(chan struct{})
		doneCh := make(chan struct{})
		s.stopTick = stopCh
		s.tickDoneCh = doneCh
		go s.refreshLoop(stopCh, doneCh, s.cfg.RefreshInterval)
	}
	s.mu.Unlock()
	return nil
}

func (s *Screen) refreshLoop(stopCh <-chan struct{}, doneCh chan<- struct{}, interval time.Duration) {
	defer close(doneCh)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-t.C:
			s.mu.Lock()
			if s.closed || s.stopTick != stopCh || len(s.lastFrame) == 0 || s.devPath == "" {
				s.mu.Unlock()
				return
			}
			devPath := s.devPath
			frame := append([]byte(nil), s.lastFrame...)
			s.mu.Unlock()
			_ = s.writeFrame(devPath, frame)
		}
	}
}

// Clear stops any active refresh loop and blanks the dot-matrix panel.
func (s *Screen) Clear() error {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()

	s.stopRefreshAndWaitLocked()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return hal.ErrUnavailable
	}
	devPath, info, ok := s.ensureLocked()
	s.mu.Unlock()
	if !ok {
		return hal.ErrUnavailable
	}
	blank := make([]byte, FrameBytes(info))
	if err := s.writeFrame(devPath, blank); err != nil {
		return err
	}
	s.mu.Lock()
	s.active = false
	s.lastFrame = nil
	s.mu.Unlock()
	return nil
}

// Close stops background refresh workers and blanks the panel if it was active.
func (s *Screen) Close() error {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()

	s.stopRefreshAndWaitLocked()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	wasActive := s.active
	devPath := s.devPath
	info := s.info
	s.active = false
	s.lastFrame = nil
	s.mu.Unlock()

	if wasActive && devPath != "" && info.Width > 0 && info.Height > 0 {
		return s.writeFrame(devPath, make([]byte, FrameBytes(info)))
	}
	return nil
}

// FrameBytes returns the required byte size of one framebuffer frame.
func FrameBytes(info Info) int {
	if info.Width <= 0 || info.Height <= 0 {
		return 0
	}
	bpp := info.BitsPerPixel
	if bpp <= 0 {
		bpp = 24
	}
	row := info.Width * (bpp / 8)
	if info.LineLength > row {
		row = info.LineLength
	}
	return row * info.Height
}

// RenderTextFrame renders text centered into an RGB/BGR/grayscale framebuffer.
func RenderTextFrame(info Info, text string, fg [3]uint8) []byte {
	n := FrameBytes(info)
	if n == 0 {
		return nil
	}
	buf := make([]byte, n)
	if strings.TrimSpace(text) == "" {
		return buf
	}

	type glyph struct {
		w    int
		rows [5]uint8
	}
	var glyphs []glyph
	totalW := 0
	for i, r := range strings.ToUpper(text) {
		cols, rows := glyphBitmap(r)
		if i > 0 {
			totalW++
		}
		totalW += cols
		glyphs = append(glyphs, glyph{w: cols, rows: rows})
	}
	if totalW == 0 {
		return buf
	}

	const fontH = 5
	startX := (info.Width - totalW) / 2
	startY := (info.Height - fontH) / 2

	setPx := func(x, y int) {
		if x < 0 || x >= info.Width || y < 0 || y >= info.Height {
			return
		}
		bpp := info.BitsPerPixel
		if bpp <= 0 {
			bpp = 24
		}
		stride := info.Width * (bpp / 8)
		if info.LineLength > stride {
			stride = info.LineLength
		}
		off := y*stride + x*(bpp/8)
		switch bpp {
		case 8:
			// Grayscale / monochrome dot matrix.
			buf[off] = uint8((int(fg[0]) + int(fg[1]) + int(fg[2])) / 3)
		case 24, 32:
			rOff := info.RedOffset / 8
			gOff := info.GreenOffset / 8
			bOff := info.BlueOffset / 8
			if rOff == 0 && gOff == 0 && bOff == 0 {
				rOff, gOff, bOff = 0, 1, 2
			}
			pxBytes := bpp / 8
			if rOff < pxBytes {
				buf[off+rOff] = fg[0]
			}
			if gOff < pxBytes {
				buf[off+gOff] = fg[1]
			}
			if bOff < pxBytes {
				buf[off+bOff] = fg[2]
			}
			if bpp == 32 {
				// Fill unused alpha/X byte (e.g. XRGB8888 / RGBA8888) cleanly as 0xff.
				for c := 0; c < 4; c++ {
					if c != rOff && c != gOff && c != bOff {
						buf[off+c] = 0xff
					}
				}
			}
		}
	}

	cursorX := startX
	for _, g := range glyphs {
		for row := 0; row < fontH; row++ {
			bits := g.rows[row]
			for col := 0; col < g.w; col++ {
				if bits&(1<<uint(g.w-1-col)) != 0 {
					setPx(cursorX+col, startY+row)
				}
			}
		}
		cursorX += g.w + 1
	}
	return buf
}

// 3x5 compact pixel bitmap font (1-col narrow ':'/'.', 3-col alphanumeric/symbols)
// encoded MSB-left per row, sized so "12:34" (17x5) and "-18°C" fit both 21x12
// (Orion) and 25x16 (Max) matrices with clean bezels.
func glyphBitmap(r rune) (int, [5]uint8) {
	switch r {
	case '0':
		return 3, [5]uint8{0b111, 0b101, 0b101, 0b101, 0b111}
	case '1':
		return 3, [5]uint8{0b010, 0b110, 0b010, 0b010, 0b111}
	case '2':
		return 3, [5]uint8{0b111, 0b001, 0b111, 0b100, 0b111}
	case '3':
		return 3, [5]uint8{0b111, 0b001, 0b111, 0b001, 0b111}
	case '4':
		return 3, [5]uint8{0b101, 0b101, 0b111, 0b001, 0b001}
	case '5':
		return 3, [5]uint8{0b111, 0b100, 0b111, 0b001, 0b111}
	case '6':
		return 3, [5]uint8{0b111, 0b100, 0b111, 0b101, 0b111}
	case '7':
		return 3, [5]uint8{0b111, 0b001, 0b001, 0b010, 0b010}
	case '8':
		return 3, [5]uint8{0b111, 0b101, 0b111, 0b101, 0b111}
	case '9':
		return 3, [5]uint8{0b111, 0b101, 0b111, 0b001, 0b111}
	case ':':
		return 1, [5]uint8{0b0, 0b1, 0b0, 0b1, 0b0}
	case '.':
		return 1, [5]uint8{0b0, 0b0, 0b0, 0b0, 0b1}
	case '-':
		return 3, [5]uint8{0b000, 0b000, 0b111, 0b000, 0b000}
	case '+':
		return 3, [5]uint8{0b000, 0b010, 0b111, 0b010, 0b000}
	case '°', '\'':
		return 3, [5]uint8{0b010, 0b101, 0b010, 0b000, 0b000}
	case '%':
		return 3, [5]uint8{0b101, 0b001, 0b010, 0b100, 0b101}
	case 'A':
		return 3, [5]uint8{0b010, 0b101, 0b111, 0b101, 0b101}
	case 'B':
		return 3, [5]uint8{0b110, 0b101, 0b110, 0b101, 0b110}
	case 'C':
		return 3, [5]uint8{0b011, 0b100, 0b100, 0b100, 0b011}
	case 'D':
		return 3, [5]uint8{0b110, 0b101, 0b101, 0b101, 0b110}
	case 'E':
		return 3, [5]uint8{0b111, 0b100, 0b110, 0b100, 0b111}
	case 'F':
		return 3, [5]uint8{0b111, 0b100, 0b110, 0b100, 0b100}
	case 'G':
		return 3, [5]uint8{0b111, 0b100, 0b101, 0b101, 0b111}
	case 'H':
		return 3, [5]uint8{0b101, 0b101, 0b111, 0b101, 0b101}
	case 'I':
		return 3, [5]uint8{0b111, 0b010, 0b010, 0b010, 0b111}
	case 'J':
		return 3, [5]uint8{0b001, 0b001, 0b001, 0b101, 0b111}
	case 'K':
		return 3, [5]uint8{0b101, 0b101, 0b110, 0b101, 0b101}
	case 'L':
		return 3, [5]uint8{0b100, 0b100, 0b100, 0b100, 0b111}
	case 'M':
		return 3, [5]uint8{0b101, 0b111, 0b101, 0b101, 0b101}
	case 'N':
		return 3, [5]uint8{0b110, 0b101, 0b101, 0b101, 0b101}
	case 'O':
		return 3, [5]uint8{0b111, 0b101, 0b101, 0b101, 0b111}
	case 'P':
		return 3, [5]uint8{0b111, 0b101, 0b111, 0b100, 0b100}
	case 'Q':
		return 3, [5]uint8{0b111, 0b101, 0b101, 0b111, 0b001}
	case 'R':
		return 3, [5]uint8{0b110, 0b101, 0b110, 0b101, 0b101}
	case 'S':
		return 3, [5]uint8{0b011, 0b100, 0b010, 0b001, 0b110}
	case 'T':
		return 3, [5]uint8{0b111, 0b010, 0b010, 0b010, 0b010}
	case 'U':
		return 3, [5]uint8{0b101, 0b101, 0b101, 0b101, 0b111}
	case 'V':
		return 3, [5]uint8{0b101, 0b101, 0b101, 0b101, 0b010}
	case 'W':
		return 3, [5]uint8{0b101, 0b101, 0b101, 0b111, 0b101}
	case 'X':
		return 3, [5]uint8{0b101, 0b101, 0b010, 0b101, 0b101}
	case 'Y':
		return 3, [5]uint8{0b101, 0b101, 0b010, 0b010, 0b010}
	case 'Z':
		return 3, [5]uint8{0b111, 0b001, 0b010, 0b100, 0b111}
	case ' ':
		return 2, [5]uint8{}
	default:
		_ = fmt.Sprintf // keep fmt available if diagnostics needed later
		return 2, [5]uint8{0b00, 0b00, 0b00, 0b00, 0b00}
	}
}
