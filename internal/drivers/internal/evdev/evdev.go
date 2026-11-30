// Package evdev reads Linux /dev/input/event* devices and forwards
// button and switch events. The struct input_event layout is selected
// by build architecture (24 bytes on 64-bit, 16 bytes on 32-bit).
package evdev

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/OpenYAS/yass/pkg/hal"
)

// Linux evdev codes used by the station buttons and switches.
const (
	keyMute       = 113 // KEY_MUTE (hardware microphone switch)
	keyVolumeDown = 114 // KEY_VOLUMEDOWN
	keyVolumeUp   = 115 // KEY_VOLUMEUP
	keyPlayPause  = 164 // KEY_PLAYPAUSE
	keyVoiceCmd   = 582 // KEY_VOICECOMMAND (Max/Orion panel — same code)
	keyScreensav  = 581 // KEY_SCREENSAVER (Orion panel arc/circle gesture)
	keyPageUp     = 104 // KEY_PAGEUP (Max rotary ring, clockwise)
	keyPageDown   = 109 // KEY_PAGEDOWN (Max rotary ring, counter-clockwise)
	evTypeKey     = 1   // EV_KEY
	evTypeSwitch  = 5   // EV_SW
	swMute        = 14  // SW_MUTE: authoritative mic-switch state
	evTypeSync    = 0   // EV_SYN
	synReport     = 0   // SYN_REPORT
	synDropped    = 3   // SYN_DROPPED
	evTypeAbs     = 3   // EV_ABS
	absX          = 0   // ABS_X (Station 3 outer rotary groove)
	absIdleReset  = 400 * time.Millisecond
)

// eventSize returns sizeof(struct input_event) for the running build:
// 24 bytes on 64-bit (16-byte timeval), 16 bytes on 32-bit (8-byte
// timeval). The stock stations run 32-bit userland, but yassd itself
// may be built for either architecture.
func eventSize() int {
	switch runtime.GOARCH {
	case "arm64", "amd64", "riscv64", "loong64", "ppc64", "ppc64le", "s390x", "mips64", "mips64le":
		return 24
	default:
		return 16
	}
}

// decodeEvent extracts type, code and value from one raw input_event.
// The timeval is skipped, so both layouts share the tail offsets
// relative to the end of the struct.
func decodeEvent(buf []byte) (typ, code uint16, value int32) {
	n := len(buf)
	typ = binary.LittleEndian.Uint16(buf[n-8 : n-6])
	code = binary.LittleEndian.Uint16(buf[n-6 : n-4])
	value = int32(binary.LittleEndian.Uint32(buf[n-4:]))
	return typ, code, value
}

// Listener reads one evdev device in a background goroutine and
// forwards button events. Missing or unreadable devices are logged and
// skipped; they are not fatal.
type Listener struct {
	lg          *log.Logger
	events      chan<- hal.InputEvent
	onMute      func(bool)
	onMuteState func(muted, known bool)
	devPath     string
	// key582Action maps code 582 to hal.ButtonAction instead of
	// hal.ButtonPlayPause. On Lite the touch play/pause zone emits 582
	// (driver play/pause semantics); on the Max panel the same code is
	// KEY_VOICECOMMAND — the Alice button.
	key582Action bool
	// Lite's gpio-keys-filter reports the latched mic state as EV_KEY.
	latchedMuteKey bool
	switchMute     bool
	readMuteKey    func(io.ReadCloser) (bool, error)
	readMuteSwitch func(io.ReadCloser) (bool, error)
	absPeriod      int
	absStep        int
	nowFn          func() time.Time

	mu      sync.Mutex
	cancel  context.CancelFunc
	started bool
	done    chan struct{}
	open    func(string) (io.ReadCloser, error)
}

// Option configures a Listener.
type Option func(*Listener)

// WithActionKey582 maps code 582 to hal.ButtonAction (Max/Orion panel
// semantics: KEY_VOICECOMMAND). Default maps it to hal.ButtonPlayPause
// (Lite touch semantics).
func WithActionKey582() Option {
	return func(l *Listener) { l.key582Action = true }
}

// WithLatchedMuteKey interprets KEY_MUTE values 0 and 1 as switch levels.
// It also reports the current kernel key state via EVIOCGKEY when opened
// and after SYN_DROPPED. Use only on devices with latching EV_KEY mic mute
// (e.g. Station Lite).
func WithLatchedMuteKey() Option {
	return func(l *Listener) {
		l.latchedMuteKey = true
		l.readMuteKey = readMuteKey
	}
}

// WithSwitchMute marks the device as reporting microphone mute via EV_SW /
// SW_MUTE_DEVICE (code 14). It queries initial switch state via EVIOCGSW,
// recovers switch state after SYN_DROPPED, and ignores transient KEY_MUTE
// events emitted alongside the hardware slide switch.
func WithSwitchMute() Option {
	return func(l *Listener) {
		l.switchMute = true
		l.readMuteSwitch = readMuteSwitch
	}
}

// WithMuteState receives confirmed mute state transitions (known=true) as
// well as unknown-state notifications (known=false) when opening the device
// or reading EVIOCGKEY/EVIOCGSW fails.
func WithMuteState(fn func(muted, known bool)) Option {
	return func(l *Listener) { l.onMuteState = fn }
}

// WithABSXRotary decodes wrapped circular EV_ABS/ABS_X events (e.g.
// period=1000, step=50 on Station 3's outer groove) into ButtonVolumeUp
// (clockwise, increasing) and ButtonVolumeDown (counter-clockwise) step pairs.
func WithABSXRotary(period, step int) Option {
	return func(l *Listener) {
		l.absPeriod = period
		l.absStep = step
	}
}

// WithOpener supplies the device opener. Its reader must unblock Read when
// closed, just like an evdev file. It is useful for hardware-free tests.
func WithOpener(open func(string) (io.ReadCloser, error)) Option {
	return func(l *Listener) { l.open = open }
}

// New creates a listener for devPath. onMute is invoked with the mic
// switch state; it may be nil.
func New(lg *log.Logger, devPath string, events chan<- hal.InputEvent, onMute func(bool), opts ...Option) *Listener {
	if lg == nil {
		lg = log.Default()
	}
	l := &Listener{lg: lg, events: events, onMute: onMute, devPath: devPath,
		open: func(path string) (io.ReadCloser, error) { return os.Open(path) }}
	for _, o := range opts {
		o(l)
	}
	return l
}

// Start opens the device in a background goroutine. The listener is one-shot:
// Start is idempotent, including after EOF or Stop.
func (l *Listener) Start(ctx context.Context) {
	l.mu.Lock()
	if l.started {
		l.mu.Unlock()
		return
	}
	l.started = true
	listenCtx, cancel := context.WithCancel(ctx)
	l.cancel = cancel
	l.done = make(chan struct{}) // Register completion before Stop can observe Start.
	done := l.done
	l.mu.Unlock()

	ready := make(chan struct{})
	markReady := sync.OnceFunc(func() { close(ready) })
	go func() {
		defer close(done)
		defer cancel()
		defer markReady()
		l.listen(listenCtx, markReady)
	}()
	if l.latchedMuteKey || l.switchMute {
		<-ready
	}
}

// Stop cancels the listener, closes the device and joins all listener work.
// Stop is idempotent, including concurrent calls. Callbacks must not call Stop.
func (l *Listener) Stop() {
	l.mu.Lock()
	cancel, done := l.cancel, l.done
	// Stop before Start consumes the one-shot listener too, so an owner
	// may safely close its event channel after Stop returns.
	l.started = true
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done // Every caller joins, including concurrent Stop calls.
	}
}

func (l *Listener) listen(ctx context.Context, markReady func()) {
	if ctx.Err() != nil {
		return
	}
	f, err := l.open(l.devPath)
	if err != nil {
		l.lg.Printf("[yass] input: cannot open %s: %v", l.devPath, err)
		if (l.latchedMuteKey || l.switchMute) && l.onMuteState != nil {
			l.onMuteState(false, false)
		}
		return
	}
	var closeOnce sync.Once
	closeDevice := func() { closeOnce.Do(func() { _ = f.Close() }) }
	defer closeDevice()
	watchDone := make(chan struct{})
	watchExit := make(chan struct{})
	go func() {
		defer close(watchExit)
		select {
		case <-ctx.Done():
			closeDevice()
		case <-watchDone:
		}
	}()
	defer func() { close(watchDone); <-watchExit }()

	buf := make([]byte, eventSize())
	// SW_MUTE takes precedence over either KEY_MUTE profile.
	sawSwitch := l.switchMute
	var haveMute, haveKnown, muted, reported bool
	notifyMute := func(next, known bool) {
		if l.onMuteState != nil {
			l.onMuteState(next, known)
		}
		if known && l.onMute != nil {
			l.onMute(next)
		}
		reported = true
	}
	markUnknown := func() {
		if reported && !haveKnown {
			return
		}
		haveKnown = false
		notifyMute(muted, false)
	}
	defer func() {
		if haveMute || haveKnown || reported || l.latchedMuteKey || l.switchMute || sawSwitch {
			markUnknown()
		}
	}()
	emitMute := func(next bool) {
		if haveMute && haveKnown && muted == next {
			return
		}
		changed := !haveMute || muted != next
		haveMute, haveKnown, muted = true, true, next
		notifyMute(next, true)
		markReady()
		if l.events == nil || !changed {
			return
		}
		// The callback and consumer must see the same transitions. Preserve
		// mute events under backpressure and unblock on shutdown.
		select {
		case l.events <- hal.InputEvent{Button: hal.ButtonMicMute, Pressed: next, Time: time.Now()}:
		case <-ctx.Done():
		}
	}
	readLevel := func() {
		var (
			initial bool
			err     error
		)
		if sawSwitch || l.switchMute {
			fn := l.readMuteSwitch
			if fn == nil {
				fn = readMuteSwitch
			}
			initial, err = fn(f)
		} else if l.latchedMuteKey {
			fn := l.readMuteKey
			if fn == nil {
				fn = readMuteKey
			}
			initial, err = fn(f)
		} else {
			return
		}
		if err != nil {
			l.lg.Printf("[yass] input: cannot read mic state on %s: %v", l.devPath, err)
			markUnknown()
		} else {
			emitMute(initial)
		}
	}
	if l.latchedMuteKey || l.switchMute {
		readLevel()
	}
	markReady()
	nowFn := l.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	var rotary absRotaryState
	var dropped bool
	for {
		if ctx.Err() != nil {
			return
		}
		if _, err := io.ReadFull(f, buf); err != nil {
			markUnknown()
			return
		}

		typ, code, value := decodeEvent(buf)
		if (l.latchedMuteKey || l.switchMute || sawSwitch || haveMute || haveKnown) && typ == evTypeSync && code == synDropped {
			dropped = true
			markUnknown()
			continue
		}
		if dropped {
			if typ == evTypeSync && code == synReport {
				dropped = false
				readLevel()
			}
			continue
		}

		if typ == evTypeAbs {
			l.handleABS(ctx, code, value, nowFn(), &rotary)
			continue
		}
		if typ == evTypeSwitch && code == swMute {
			sawSwitch = true
			emitMute(value != 0)
			l.lg.Printf("[yass] input: mic switch muted=%v", value != 0)
			continue
		}
		if typ != evTypeKey {
			continue
		}

		var button string
		switch code {
		case keyMute:
			if sawSwitch || (value != 0 && value != 1) {
				continue
			}
			if l.latchedMuteKey {
				emitMute(value == 1)
			} else if value == 1 {
				emitMute(!muted)
			}
			continue
		case keyVolumeDown:
			button = hal.ButtonVolumeDown
		case keyVolumeUp:
			button = hal.ButtonVolumeUp
		case keyPageUp:
			// Max rotary ring: clockwise notch.
			button = hal.ButtonVolumeUp
		case keyPageDown:
			// Max rotary ring: counter-clockwise notch.
			button = hal.ButtonVolumeDown
		case keyPlayPause, keyVoiceCmd:
			button = hal.ButtonPlayPause
			if l.key582Action && code == keyVoiceCmd {
				// Max/Orion panel: KEY_VOICECOMMAND is the Alice button.
				button = hal.ButtonAction
			}
		case keyScreensav:
			button = hal.ButtonScreenSaver
		default:
			continue
		}

		ev := hal.InputEvent{
			Button:  button,
			Pressed: value != 0,
			Time:    time.Now(),
		}

		select {
		case l.events <- ev:
		default:
			// Drop instead of blocking the kernel read loop; subscribers
			// use the input hub which disconnects slow consumers.
		}

		if ctx.Err() != nil {
			return
		}
	}
}

type absRotaryState struct {
	hasAnchor bool
	lastVal   int
	accum     int
	lastTime  time.Time
}

func (l *Listener) handleABS(ctx context.Context, code uint16, value int32, now time.Time, st *absRotaryState) {
	if l.absPeriod <= 0 || l.absStep <= 0 || code != absX {
		return
	}
	val := int(value)
	if val < 0 || val >= l.absPeriod {
		return
	}
	if !st.hasAnchor || (!st.lastTime.IsZero() && now.Sub(st.lastTime) > absIdleReset) {
		st.hasAnchor = true
		st.lastVal = val
		st.accum = 0
		st.lastTime = now
		return
	}
	delta := val - st.lastVal
	half := l.absPeriod / 2
	if delta > half {
		delta -= l.absPeriod
	} else if delta < -half {
		delta += l.absPeriod
	}
	if delta > l.absPeriod/3 || delta < -l.absPeriod/3 {
		st.lastVal = val
		st.accum = 0
		st.lastTime = now
		return
	}
	st.lastVal = val
	st.lastTime = now
	st.accum += delta

	emitPulse := func(button string) bool {
		for _, pressed := range []bool{true, false} {
			ev := hal.InputEvent{Button: button, Pressed: pressed, Time: now}
			select {
			case l.events <- ev:
			case <-ctx.Done():
				return false
			default:
			}
		}
		return true
	}

	for st.accum >= l.absStep {
		if !emitPulse(hal.ButtonVolumeUp) {
			return
		}
		st.accum -= l.absStep
	}
	for st.accum <= -l.absStep {
		if !emitPulse(hal.ButtonVolumeDown) {
			return
		}
		st.accum += l.absStep
	}
}
