package evdev

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestDecodeEvent_BothLayouts(t *testing.T) {
	// 64-bit layout: timeval(16) + type(2) + code(2) + value(4).
	var buf64 [24]byte
	binary.LittleEndian.PutUint16(buf64[16:], 1)   // EV_KEY
	binary.LittleEndian.PutUint16(buf64[18:], 115) // KEY_VOLUMEUP
	binary.LittleEndian.PutUint32(buf64[20:], 1)   // pressed
	typ, code, val := decodeEvent(buf64[:])
	if typ != 1 || code != 115 || val != 1 {
		t.Fatalf("64-bit decode mismatch: %d %d %d", typ, code, val)
	}

	// 32-bit layout: timeval(8) + type(2) + code(2) + value(4).
	var buf32 [16]byte
	binary.LittleEndian.PutUint16(buf32[8:], 1)
	binary.LittleEndian.PutUint16(buf32[10:], 113) // KEY_MUTE
	binary.LittleEndian.PutUint32(buf32[12:], 0)
	typ, code, val = decodeEvent(buf32[:])
	if typ != 1 || code != 113 || val != 0 {
		t.Fatalf("32-bit decode mismatch: %d %d %d", typ, code, val)
	}

	if eventSize() == 0 {
		t.Fatal("eventSize must be positive")
	}
}

func rawEvent(typ, code uint16, value int32) []byte {
	b := make([]byte, eventSize())
	n := len(b)
	binary.LittleEndian.PutUint16(b[n-8:], typ)
	binary.LittleEndian.PutUint16(b[n-6:], code)
	binary.LittleEndian.PutUint32(b[n-4:], uint32(value))
	return b
}

func TestLogicalEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events [][3]int
		action bool
		want   []hal.InputEvent
		states []bool
	}{
		{name: "switch only", events: [][3]int{{5, 14, 1}, {5, 14, 1}, {1, 113, 0}, {1, 113, 1}, {5, 14, 0}, {1, 113, 1}}, want: []hal.InputEvent{{Button: hal.ButtonMicMute, Pressed: true}, {Button: hal.ButtonMicMute}}, states: []bool{true, false}},
		{name: "key fallback", events: [][3]int{{1, 113, 1}, {1, 113, 2}, {1, 113, 0}, {1, 113, 1}, {1, 113, 0}}, want: []hal.InputEvent{{Button: hal.ButtonMicMute, Pressed: true}, {Button: hal.ButtonMicMute, Pressed: false}}, states: []bool{true, false}},
		{name: "key then switch", events: [][3]int{{1, 113, 1}, {5, 14, 1}, {1, 113, 0}, {5, 14, 0}}, want: []hal.InputEvent{{Button: hal.ButtonMicMute, Pressed: true}, {Button: hal.ButtonMicMute}}, states: []bool{true, false}},
		{name: "default mapping", events: [][3]int{{1, 582, 1}, {1, 581, 1}, {1, 104, 1}, {1, 109, 0}}, want: []hal.InputEvent{{Button: hal.ButtonPlayPause, Pressed: true}, {Button: hal.ButtonScreenSaver, Pressed: true}, {Button: hal.ButtonVolumeUp, Pressed: true}, {Button: hal.ButtonVolumeDown}}},
		{name: "action mapping", action: true, events: [][3]int{{1, 582, 1}}, want: []hal.InputEvent{{Button: hal.ButtonAction, Pressed: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			for _, e := range tc.events {
				data = append(data, rawEvent(uint16(e[0]), uint16(e[1]), int32(e[2]))...)
			}
			events := make(chan hal.InputEvent, 32)
			var states []bool
			opts := []Option{WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })}
			if tc.action {
				opts = append(opts, WithActionKey582())
			}
			l := New(log.New(io.Discard, "", 0), "injected", events, func(v bool) { states = append(states, v) }, opts...)
			l.Start(context.Background())
			<-l.done
			l.Stop()
			close(events)
			var got []hal.InputEvent
			for ev := range events {
				ev.Time = time.Time{}
				got = append(got, ev)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("events got %#v want %#v", got, tc.want)
			}
			if !reflect.DeepEqual(states, tc.states) {
				t.Fatalf("states %v want %v", states, tc.states)
			}
		})
	}
}

func TestLatchedMuteKey_FastPressesAndBackpressure(t *testing.T) {
	var data []byte
	for press := 0; press < 10; press++ {
		level := int32(press % 2)
		// Repeated reports of the same level and kernel autorepeat are
		// redundant. The next opposite level is a new physical click.
		for _, value := range []int32{level, level, 2} {
			data = append(data, rawEvent(evTypeKey, keyMute, value)...)
		}
		data = append(data, rawEvent(0, 0, 0)...)
	}
	events := make(chan hal.InputEvent, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	l := New(nil, "injected", events, nil, WithLatchedMuteKey(),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }))
	l.readMuteKey = func(io.ReadCloser) (bool, error) { return true, nil }
	l.Start(ctx)
	defer l.Stop()
	for index := 0; index <= 10; index++ {
		select {
		case got := <-events:
			if want := index%2 == 0; got.Button != hal.ButtonMicMute || got.Pressed != want {
				t.Fatalf("transition %d: got %+v, want mute=%v", index, got, want)
			}
		case <-ctx.Done():
			t.Fatalf("missing transition %d under backpressure", index)
		}
	}
	<-l.done
	if len(events) != 0 {
		t.Fatal("unexpected transition after ten presses")
	}
}

func TestLatchedMuteKey_ResyncAfterDroppedReport(t *testing.T) {
	var data []byte
	for _, e := range [][3]int{{0, 3, 0}, {1, 113, 1}, {0, 0, 0}, {1, 113, 1}} {
		data = append(data, rawEvent(uint16(e[0]), uint16(e[1]), int32(e[2]))...)
	}
	events := make(chan hal.InputEvent, 4)
	var states []bool
	reads := 0
	l := New(nil, "injected", events, func(muted bool) { states = append(states, muted) },
		WithLatchedMuteKey(), WithOpener(func(string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}))
	l.readMuteKey = func(io.ReadCloser) (bool, error) {
		reads++
		return reads > 1, nil
	}
	l.Start(context.Background())
	<-l.done
	if reads != 2 || !reflect.DeepEqual(states, []bool{false, true}) || len(events) != 2 {
		t.Fatalf("reads=%d states=%v events=%d", reads, states, len(events))
	}
}

type blockedReader struct {
	reading, closed, release chan struct{}
	once                     sync.Once
	closes                   atomic.Int32
}

func (r *blockedReader) Read([]byte) (int, error) {
	close(r.reading)
	<-r.closed
	<-r.release
	return 0, io.EOF
}
func (r *blockedReader) Close() error {
	r.closes.Add(1)
	r.once.Do(func() { close(r.closed) })
	return nil
}

func TestStopAllCallersJoinAndStartIsOneShot(t *testing.T) {
	r := &blockedReader{reading: make(chan struct{}), closed: make(chan struct{}), release: make(chan struct{})}
	var opens atomic.Int32
	events := make(chan hal.InputEvent)
	l := New(nil, "injected", events, nil, WithOpener(func(string) (io.ReadCloser, error) { opens.Add(1); return r, nil }))
	l.Start(context.Background())
	l.Start(context.Background())
	select {
	case <-r.reading:
	case <-time.After(time.Second):
		t.Fatal("reader not started")
	}
	stopped := make(chan struct{}, 8)
	for j := 0; j < 8; j++ {
		go func() { l.Stop(); stopped <- struct{}{} }()
	}
	<-r.closed
	select {
	case <-stopped:
		t.Fatal("Stop returned before reader exited")
	case <-time.After(20 * time.Millisecond):
	}
	close(r.release)
	for j := 0; j < 8; j++ {
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("Stop did not join")
		}
	}
	close(events) // Would panic if a producer survived Stop.
	l.Start(context.Background())
	l.Stop()
	if opens.Load() != 1 || r.closes.Load() != 1 {
		t.Fatalf("opens=%d closes=%d", opens.Load(), r.closes.Load())
	}
}

func TestStopBeforeStart(t *testing.T) {
	l := New(nil, "never opened", nil, nil, WithOpener(func(string) (io.ReadCloser, error) { t.Error("opened after Stop"); return nil, io.EOF }))
	l.Stop()
	l.Start(context.Background())
	l.Stop()
}

func TestABSXRotary_WrapJumpAndIdle(t *testing.T) {
	// Sequence:
	//  - Anchor at 960 -> move CW through wrap: 990 (+30), 20 (+30, total 60 -> Vol+), 75 (+55, total 65 -> Vol+)
	//  - Move CCW across wrap: 40 (-35, rem 15 -> -20), 990 (-50, total -70 -> Vol-)
	//  - Sudden discontinuity jump (+450) -> re-anchors without emitting events
	//  - Idle gap (>400ms) -> re-anchors without emitting events, then +60 -> Vol+
	values := []int32{960, 990, 20, 75, 40, 990, 440, 100, 160}
	var data []byte
	for _, v := range values {
		data = append(data, rawEvent(evTypeAbs, absX, v)...)
	}

	events := make(chan hal.InputEvent, 32)
	t0 := time.Unix(1000, 0)
	stepTimes := []time.Time{
		t0,
		t0.Add(20 * time.Millisecond),
		t0.Add(40 * time.Millisecond),
		t0.Add(60 * time.Millisecond),
		t0.Add(80 * time.Millisecond),
		t0.Add(100 * time.Millisecond),
		t0.Add(120 * time.Millisecond),
		t0.Add(700 * time.Millisecond), // >400ms idle reset
		t0.Add(720 * time.Millisecond),
	}
	idx := 0
	l := New(log.New(io.Discard, "", 0), "injected", events, nil,
		WithABSXRotary(1000, 50),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }))
	l.nowFn = func() time.Time {
		if idx >= len(stepTimes) {
			return stepTimes[len(stepTimes)-1]
		}
		ts := stepTimes[idx]
		idx++
		return ts
	}
	l.Start(context.Background())
	<-l.done
	l.Stop()
	close(events)

	var got []hal.InputEvent
	for ev := range events {
		ev.Time = time.Time{}
		got = append(got, ev)
	}
	want := []hal.InputEvent{
		{Button: hal.ButtonVolumeUp, Pressed: true},
		{Button: hal.ButtonVolumeUp, Pressed: false},
		{Button: hal.ButtonVolumeUp, Pressed: true},
		{Button: hal.ButtonVolumeUp, Pressed: false},
		{Button: hal.ButtonVolumeDown, Pressed: true},
		{Button: hal.ButtonVolumeDown, Pressed: false},
		{Button: hal.ButtonVolumeUp, Pressed: true},
		{Button: hal.ButtonVolumeUp, Pressed: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ABS_X rotary got %#v, want %#v", got, want)
	}
}

func TestSwitchMute_InitialProbeResyncAndUnknownState(t *testing.T) {
	// 1) Initial EVIOCGSW muted=true, ignores transient KEY_MUTE, recovers via EVIOCGSW after SYN_DROPPED.
	var data []byte
	for _, e := range [][3]int{
		{evTypeKey, keyMute, 1},
		{evTypeKey, keyMute, 0},
		{evTypeSync, synDropped, 0},
		{evTypeSync, synReport, 0},
	} {
		data = append(data, rawEvent(uint16(e[0]), uint16(e[1]), int32(e[2]))...)
	}
	type stateReport struct{ muted, known bool }
	var reports []stateReport
	events := make(chan hal.InputEvent, 8)
	reads := 0
	l := New(log.New(io.Discard, "", 0), "injected", events, nil,
		WithSwitchMute(),
		WithMuteState(func(muted, known bool) { reports = append(reports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }),
	)
	l.readMuteSwitch = func(io.ReadCloser) (bool, error) {
		reads++
		return reads == 1, nil // true initially, false after SYN_DROPPED
	}
	l.Start(context.Background())
	<-l.done
	l.Stop()
	close(events)

	if reads != 2 {
		t.Fatalf("expected 2 EVIOCGSW switch reads (init + SYN_DROPPED), got %d", reads)
	}
	wantReports := []stateReport{{true, true}, {true, false}, {false, true}, {false, false}}
	if !reflect.DeepEqual(reports, wantReports) {
		t.Fatalf("reports = %+v, want %+v", reports, wantReports)
	}

	// 2) Failed open/probe must signal known=false, never confirmed unmuted (false, true).
	var errReports []stateReport
	lErr := New(log.New(io.Discard, "", 0), "/missing/evdev", nil, nil,
		WithSwitchMute(),
		WithMuteState(func(muted, known bool) { errReports = append(errReports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return nil, io.ErrUnexpectedEOF }),
	)
	lErr.Start(context.Background())
	<-lErr.done
	lErr.Stop()
	if !reflect.DeepEqual(errReports, []stateReport{{false, false}}) {
		t.Fatalf("open failure reports = %+v, want [{muted:false known:false}]", errReports)
	}

	// 3) Failed SYN_DROPPED EVIOCGSW probe preserves muted=true while setting known=false.
	var dropData []byte
	dropData = append(dropData, rawEvent(evTypeSync, synDropped, 0)...)
	dropData = append(dropData, rawEvent(evTypeSync, synReport, 0)...)
	var dropReports []stateReport
	dropReads := 0
	lDrop := New(log.New(io.Discard, "", 0), "injected", nil, nil,
		WithSwitchMute(),
		WithMuteState(func(muted, known bool) { dropReports = append(dropReports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(dropData)), nil }),
	)
	lDrop.readMuteSwitch = func(io.ReadCloser) (bool, error) {
		dropReads++
		if dropReads == 1 {
			return true, nil
		}
		return false, io.ErrClosedPipe
	}
	lDrop.Start(context.Background())
	<-lDrop.done
	lDrop.Stop()
	wantDrop := []stateReport{{true, true}, {true, false}}
	if !reflect.DeepEqual(dropReports, wantDrop) {
		t.Fatalf("SYN_DROPPED failure reports = %+v, want %+v", dropReports, wantDrop)
	}
}

func TestSwitchMute_SynDroppedSameValueResyncsKnownTrue(t *testing.T) {
	type stateReport struct{ muted, known bool }
	var data []byte
	data = append(data, rawEvent(evTypeSync, synDropped, 0)...)
	data = append(data, rawEvent(evTypeSync, synReport, 0)...)

	var reports []stateReport
	events := make(chan hal.InputEvent, 8)
	reads := 0
	l := New(log.New(io.Discard, "", 0), "injected", events, nil,
		WithSwitchMute(),
		WithMuteState(func(muted, known bool) { reports = append(reports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }),
	)
	l.readMuteSwitch = func(io.ReadCloser) (bool, error) {
		reads++
		return true, nil // muted stays true across SYN_DROPPED -> SYN_REPORT!
	}
	l.Start(context.Background())
	<-l.done
	l.Stop()
	close(events)

	if reads != 2 {
		t.Fatalf("expected 2 EVIOCGSW reads, got %d", reads)
	}
	// Must transition: (true,true) -> SYN_DROPPED (true,false) -> SYN_REPORT (true,true) -> EOF (true,false).
	want := []stateReport{{true, true}, {true, false}, {true, true}, {true, false}}
	if !reflect.DeepEqual(reports, want) {
		t.Fatalf("reports = %+v, want %+v", reports, want)
	}
	if len(events) != 1 {
		t.Fatalf("expected only initial ButtonMicMute event without duplicate on unchanged resync, got %d", len(events))
	}
}

func TestKeyMute_ReadErrorAndStopInvalidateKnownState(t *testing.T) {
	type stateReport struct{ muted, known bool }

	// 1. Latched KEY_MUTE: SYN_DROPPED invalidates known, readMuteKey resyncs same value, Stop invalidates known.
	pr, pw := io.Pipe()
	var latchedReports []stateReport
	l := New(log.New(io.Discard, "", 0), "injected", nil, nil,
		WithLatchedMuteKey(),
		WithMuteState(func(muted, known bool) { latchedReports = append(latchedReports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return pr, nil }),
	)
	l.readMuteKey = func(io.ReadCloser) (bool, error) { return false, nil }
	l.Start(context.Background())
	_, _ = pw.Write(rawEvent(evTypeSync, synDropped, 0))
	_, _ = pw.Write(rawEvent(evTypeSync, synReport, 0))
	_ = pw.Close()
	<-l.done
	l.Stop()
	wantLatched := []stateReport{{false, true}, {false, false}, {false, true}, {false, false}}
	if !reflect.DeepEqual(latchedReports, wantLatched) {
		t.Fatalf("latched reports = %+v, want %+v", latchedReports, wantLatched)
	}

	// 2. Toggle KEY_MUTE profile: transitions known=true, invalidates known=false on SYN_DROPPED and device close.
	var toggleData []byte
	toggleData = append(toggleData, rawEvent(evTypeKey, keyMute, 1)...)
	toggleData = append(toggleData, rawEvent(evTypeSync, synDropped, 0)...)
	toggleData = append(toggleData, rawEvent(evTypeSync, synReport, 0)...)
	toggleData = append(toggleData, rawEvent(evTypeKey, keyMute, 1)...)
	var toggleReports []stateReport
	lToggle := New(log.New(io.Discard, "", 0), "injected", nil, nil,
		WithMuteState(func(muted, known bool) { toggleReports = append(toggleReports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(toggleData)), nil }),
	)
	lToggle.Start(context.Background())
	<-lToggle.done
	lToggle.Stop()
	wantToggle := []stateReport{{true, true}, {true, false}, {false, true}, {false, false}}
	if !reflect.DeepEqual(toggleReports, wantToggle) {
		t.Fatalf("toggle reports = %+v, want %+v", toggleReports, wantToggle)
	}

	// 3. Initial readLevel failure signals known=false without duplicate unknown emission on EOF.
	var failReports []stateReport
	lFail := New(log.New(io.Discard, "", 0), "injected", nil, nil,
		WithSwitchMute(),
		WithMuteState(func(muted, known bool) { failReports = append(failReports, stateReport{muted, known}) }),
		WithOpener(func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nil)), nil }),
	)
	lFail.readMuteSwitch = func(io.ReadCloser) (bool, error) { return false, io.ErrUnexpectedEOF }
	lFail.Start(context.Background())
	<-lFail.done
	lFail.Stop()
	if !reflect.DeepEqual(failReports, []stateReport{{false, false}}) {
		t.Fatalf("initial readLevel fail reports = %+v, want [{false false}]", failReports)
	}
}
