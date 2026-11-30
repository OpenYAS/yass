package main

// LED snapshot/restoration regression tests for the led_individual and
// led_animation HIL scenarios. All tests run in-memory (mock LED state and a
// fake node reader) — no sysfs and no physical hardware is touched.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenYAS/yass"
)

// findScenario returns the scenario with the given ID.
func findScenario(t *testing.T, id string) Scenario {
	t.Helper()
	for _, s := range getScenarios() {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("scenario %q not found", id)
	return Scenario{}
}

// withSnapshotSeam replaces the LED snapshot seam for the duration of the
// test and restores it automatically.
func withSnapshotSeam(t *testing.T, snap func() ([][3]uint8, error)) {
	t.Helper()
	prev := readLEDsSnapshot
	readLEDsSnapshot = snap
	t.Cleanup(func() { readLEDsSnapshot = prev })
}

// fakeLEDState is an in-memory stand-in for the sysfs LED nodes.
type fakeLEDState struct {
	mu      sync.Mutex
	nodes   map[string]string // node name -> raw brightness value
	readErr map[string]error  // node name -> simulated I/O error
	calls   int               // number of snapshot() calls
}

func newFakeLEDState() *fakeLEDState {
	return &fakeLEDState{
		nodes:   map[string]string{},
		readErr: map[string]error{},
	}
}

// setAll fills all 9 channels with the given per-ring colors.
func (f *fakeLEDState) setAll(rgb [][3]uint8) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for ring := 1; ring <= ledRingCount; ring++ {
		c := rgb[ring-1]
		f.nodes[fmt.Sprintf("micro:red:ring%d", ring)] = fmt.Sprint(c[0])
		f.nodes[fmt.Sprintf("micro:green:ring%d", ring)] = fmt.Sprint(c[1])
		f.nodes[fmt.Sprintf("micro:blue:ring%d", ring)] = fmt.Sprint(c[2])
	}
}

// drop removes one node entirely (simulating a missing sysfs channel).
func (f *fakeLEDState) drop(node string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.nodes, node)
}

// failRead makes one node return an I/O error instead of its value.
func (f *fakeLEDState) failRead(node string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readErr[node] = err
}

// snapshot reads through the same reader the real sysfs path would use.
func (f *fakeLEDState) snapshot() ([][3]uint8, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return readLEDsSnapshotFrom(func(node string) ([]byte, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if e, ok := f.readErr[node]; ok {
			return nil, e
		}
		if v, ok := f.nodes[node]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	})
}

func nodeFor(ring int, color string) string {
	return fmt.Sprintf("micro:%s:ring%d", color, ring)
}

// --- readLEDsSnapshotFrom unit tests ---

func fullNodeMap(rgb [][3]uint8) func(string) ([]byte, error) {
	nodes := map[string]string{}
	for ring := 1; ring <= ledRingCount; ring++ {
		c := rgb[ring-1]
		nodes[nodeFor(ring, "red")] = fmt.Sprint(c[0])
		nodes[nodeFor(ring, "green")] = fmt.Sprint(c[1])
		nodes[nodeFor(ring, "blue")] = fmt.Sprint(c[2])
	}
	return func(node string) ([]byte, error) {
		if v, ok := nodes[node]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	}
}

// Успешное чтение всех каналов: полный достоверный снимок.
func TestReadLEDsSnapshotFrom_Complete(t *testing.T) {
	colors, err := readLEDsSnapshotFrom(fullNodeMap([][3]uint8{
		{10, 20, 30}, {40, 50, 60}, {70, 80, 90},
	}))
	if err != nil {
		t.Fatalf("expected complete snapshot, got error: %v", err)
	}
	want := [][3]uint8{{10, 20, 30}, {40, 50, 60}, {70, 80, 90}}
	for i := 0; i < ledRingCount; i++ {
		if colors[i] != want[i] {
			t.Fatalf("ring %d: expected %v, got %v", i+1, want[i], colors[i])
		}
	}
}

// Значения клампятся в диапазон 0..255 без ошибок.
func TestReadLEDsSnapshotFrom_ValueClamping(t *testing.T) {
	nodes := map[string]string{
		nodeFor(1, "red"):   "0",
		nodeFor(1, "green"): "255",
		nodeFor(1, "blue"):  "300", // переполнение → 255
		nodeFor(2, "red"):   "-5",  // отрицательное → 0
		nodeFor(2, "green"): "1",
		nodeFor(2, "blue"):  "2",
		nodeFor(3, "red"):   "3",
		nodeFor(3, "green"): "4",
		nodeFor(3, "blue"):  "5",
	}
	colors, err := readLEDsSnapshotFrom(func(node string) ([]byte, error) {
		if v, ok := nodes[node]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if colors[0] != [3]uint8{0, 255, 255} {
		t.Fatalf("ring 1 clamping: got %v", colors[0])
	}
	if colors[1] != [3]uint8{0, 1, 2} {
		t.Fatalf("ring 2 clamping: got %v", colors[1])
	}
	if colors[2] != [3]uint8{3, 4, 5} {
		t.Fatalf("ring 3: got %v", colors[2])
	}
}

// Частичное чтение: один канал отсутствует — ошибка, а не снимок с нулями.
func TestReadLEDsSnapshotFrom_MissingChannelIsPartial(t *testing.T) {
	_, err := readLEDsSnapshotFrom(func(node string) ([]byte, error) {
		if node == nodeFor(2, "blue") {
			return nil, os.ErrNotExist // exists in the layout, but missing
		}
		return []byte("1"), nil
	})
	if !errors.Is(err, errPartialLEDSnapshot) {
		t.Fatalf("expected errPartialLEDSnapshot, got %v", err)
	}
	if !strings.Contains(err.Error(), nodeFor(2, "blue")) {
		t.Fatalf("error must name the broken channel, got: %v", err)
	}
}

// Ошибка чтения одного канала — частичный снимок с точным объяснением.
func TestReadLEDsSnapshotFrom_ReadErrorIsPartial(t *testing.T) {
	ioErr := errors.New("input/output error")
	_, err := readLEDsSnapshotFrom(func(node string) ([]byte, error) {
		if node == nodeFor(1, "red") {
			return nil, ioErr
		}
		return []byte("7"), nil
	})
	if !errors.Is(err, errPartialLEDSnapshot) {
		t.Fatalf("expected errPartialLEDSnapshot, got %v", err)
	}
	if !errors.Is(err, ioErr) {
		t.Fatalf("underlying I/O error must be wrapped, got %v", err)
	}
}

// Мусор в узле (ошибка парсинга) — частичный снимок, а не тихий ноль.
func TestReadLEDsSnapshotFrom_ParseErrorIsPartial(t *testing.T) {
	_, err := readLEDsSnapshotFrom(func(node string) ([]byte, error) {
		if node == nodeFor(3, "green") {
			return []byte("  not-a-number "), nil
		}
		return []byte("7"), nil
	})
	if !errors.Is(err, errPartialLEDSnapshot) {
		t.Fatalf("expected errPartialLEDSnapshot, got %v", err)
	}
	if !strings.Contains(err.Error(), "not-a-number") {
		t.Fatalf("error must include the raw value, got: %v", err)
	}
}

// Узлов нет вообще — это не Station Lite (mock/другой профиль), ErrNotExist.
func TestReadLEDsSnapshotFrom_NoNodesAtAll(t *testing.T) {
	colors, err := readLEDsSnapshotFrom(func(string) ([]byte, error) {
		return nil, os.ErrNotExist
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist, got %v", err)
	}
	if colors != nil {
		t.Fatalf("expected nil colors, got %v", colors)
	}
}

// --- ledRestorer: логика восстановления с инъекцией операций ---

// Нормальное восстановление: запись прошла, контрольное чтение совпало.
func TestLEDRestorer_Success(t *testing.T) {
	var written [][3]uint8
	var rErrs []error
	ledRestorer{
		write: func(c [][3]uint8) error { written = c; return nil },
		read:  func() ([][3]uint8, error) { return initialFixture, nil },
	}.restoreAndVerify(initialFixture, &rErrs)
	if len(rErrs) != 0 {
		t.Fatalf("expected no restoration errors, got %v", rErrs)
	}
	for i := 0; i < ledRingCount; i++ {
		if written[i] != initialFixture[i] {
			t.Fatalf("written colors ring %d: expected %v, got %v", i+1, initialFixture[i], written[i])
		}
	}
}

// Ошибка записи: восстановление провалилось — FAIL, контрольное чтение не выполняется.
func TestLEDRestorer_WriteError(t *testing.T) {
	writeErr := errors.New("i2c bus error on LED write")
	reads := 0
	var rErrs []error
	ledRestorer{
		write: func([][3]uint8) error { return writeErr },
		read:  func() ([][3]uint8, error) { reads++; return initialFixture, nil },
	}.restoreAndVerify(initialFixture, &rErrs)
	if len(rErrs) != 1 {
		t.Fatalf("expected exactly one restoration error, got %v", rErrs)
	}
	if !errors.Is(rErrs[0], writeErr) {
		t.Fatalf("write error must be wrapped, got %v", rErrs[0])
	}
	if reads != 0 {
		t.Fatal("verification read must be skipped after a failed write")
	}
}

// Ошибка контрольного чтения после записи — FAIL.
func TestLEDRestorer_VerificationReadError(t *testing.T) {
	verifyErr := errors.New("sysfs read failed during verification")
	var rErrs []error
	ledRestorer{
		write: func([][3]uint8) error { return nil },
		read:  func() ([][3]uint8, error) { return nil, verifyErr },
	}.restoreAndVerify(initialFixture, &rErrs)
	if len(rErrs) != 1 || !errors.Is(rErrs[0], verifyErr) {
		t.Fatalf("expected verification read error, got %v", rErrs)
	}
}

// Несовпадение контрольных значений — FAIL с указанием кольца.
func TestLEDRestorer_VerificationMismatch(t *testing.T) {
	mismatched := [][3]uint8{initialFixture[0], initialFixture[1], {1, 2, 3}}
	var rErrs []error
	ledRestorer{
		write: func([][3]uint8) error { return nil },
		read:  func() ([][3]uint8, error) { return mismatched, nil },
	}.restoreAndVerify(initialFixture, &rErrs)
	if len(rErrs) != 1 {
		t.Fatalf("expected exactly one mismatch error, got %v", rErrs)
	}
	if !strings.Contains(rErrs[0].Error(), "ring 3") {
		t.Fatalf("mismatch must name the failing ring, got %v", rErrs[0])
	}
}

// --- Сценарные тесты на mock-инстансе через шов readLEDsSnapshot ---

var initialFixture = [][3]uint8{{10, 20, 30}, {40, 50, 60}, {70, 80, 90}}

func openScenarioMock(t *testing.T) *yass.Instance {
	t.Helper()
	inst, err := yass.OpenMock(yass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func seamCalls(state *fakeLEDState) int {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.calls
}

// Нормальное восстановление после успешного теста led_individual:
// PASS, снимок вызван дважды (исходный + контрольное чтение).
func TestLEDIndividual_RestoresColorsOnSuccess(t *testing.T) {
	inst := openScenarioMock(t)

	state := newFakeLEDState()
	state.setAll(initialFixture)
	withSnapshotSeam(t, state.snapshot)

	sc := findScenario(t, "led_individual")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	status, details, runErr := sc.Run(ctx, inst)
	if status != StatusPass || runErr != nil {
		t.Fatalf("expected PASS, got status=%s details=%q err=%v", status, details, runErr)
	}
	if n := seamCalls(state); n != 2 {
		t.Fatalf("expected 2 snapshot calls (initial + verification), got %d", n)
	}
}

// Частичный снимок: оборудование НЕ изменяется, сценарий возвращает BLOCKED.
// Один вызов снимка доказывает, что путь восстановления не выполнялся:
// сценарий выходит до регистрации defer и до первой аппаратной операции.
func TestLEDIndividual_BlockedOnPartialSnapshot_NoHardwareChange(t *testing.T) {
	inst := openScenarioMock(t)

	state := newFakeLEDState()
	state.setAll(initialFixture)
	state.drop(nodeFor(2, "blue")) // один канал не читается
	withSnapshotSeam(t, state.snapshot)

	sc := findScenario(t, "led_individual")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	status, details, _ := sc.Run(ctx, inst)
	if status != StatusBlocked {
		t.Fatalf("expected StatusBlocked on partial snapshot, got %s (details: %q)", status, details)
	}
	if !strings.Contains(details, "not trustworthy") {
		t.Fatalf("details must explain the unsafe snapshot, got %q", details)
	}
	if n := seamCalls(state); n != 1 {
		t.Fatalf("expected exactly 1 snapshot call on BLOCKED path, got %d", n)
	}
}

// Несовпадение контрольных значений после восстановления — FAIL.
func TestLEDIndividual_FailOnVerificationMismatch(t *testing.T) {
	inst := openScenarioMock(t)

	calls := 0
	withSnapshotSeam(t, func() ([][3]uint8, error) {
		calls++
		if calls == 1 {
			return initialFixture, nil // исходный снимок корректен
		}
		// Контрольное чтение «видит» другое состояние железа.
		return [][3]uint8{{255, 0, 0}, {0, 255, 0}, {0, 0, 255}}, nil
	})

	sc := findScenario(t, "led_individual")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	status, details, runErr := sc.Run(ctx, inst)
	if status != StatusFail {
		t.Fatalf("expected FAIL on restoration mismatch, got %s (details %q, err %v)", status, details, runErr)
	}
	if !strings.Contains(details+errText(runErr), "restoration verification failed") {
		t.Fatalf("expected restoration verification failure, got details=%q err=%v", details, runErr)
	}
}

// Ошибка контрольного чтения после восстановления — FAIL.
func TestLEDIndividual_FailOnVerificationReadError(t *testing.T) {
	inst := openScenarioMock(t)

	verifyErr := errors.New("sysfs vanished during verification")
	calls := 0
	withSnapshotSeam(t, func() ([][3]uint8, error) {
		calls++
		if calls == 1 {
			return initialFixture, nil
		}
		return nil, verifyErr
	})

	sc := findScenario(t, "led_individual")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	status, details, runErr := sc.Run(ctx, inst)
	if status != StatusFail {
		t.Fatalf("expected FAIL on verification read error, got %s", status)
	}
	if !errors.Is(runErr, verifyErr) {
		t.Fatalf("verification error must be surfaced, got %v (details %q)", runErr, details)
	}
}

// Отмена контекста: восстановление выполняется отложенной функцией,
// сценарий завершается promptly со статусом FAIL.
func TestLEDIndividual_ContextCancelRestoresColors(t *testing.T) {
	inst := openScenarioMock(t)

	state := newFakeLEDState()
	state.setAll(initialFixture)
	withSnapshotSeam(t, state.snapshot)

	sc := findScenario(t, "led_individual")
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	var status Status
	var runErr error
	go func() {
		defer close(done)
		status, _, runErr = sc.Run(ctx, inst)
	}()

	time.Sleep(100 * time.Millisecond) // сценарий успевает применить тестовые цвета
	cancel()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("scenario did not return promptly after context cancellation")
	}

	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v (status %s)", runErr, status)
	}
	if status != StatusFail {
		t.Fatalf("cancelled scenario must not report PASS, got %s", status)
	}
	// Отложенная функция выполнила запись и контрольное чтение.
	if n := seamCalls(state); n != 2 {
		t.Fatalf("expected initial + verification snapshot calls after cancellation, got %d", n)
	}
}

// led_animation: успешный прогон с полным снимком — PASS с контрольным чтением.
func TestLEDAnimation_RestoresColorsOnSuccess(t *testing.T) {
	inst := openScenarioMock(t)

	state := newFakeLEDState()
	state.setAll(initialFixture)
	withSnapshotSeam(t, state.snapshot)

	sc := findScenario(t, "led_animation")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	status, details, runErr := sc.Run(ctx, inst)
	if status != StatusPass || runErr != nil {
		t.Fatalf("expected PASS, got status=%s details=%q err=%v", status, details, runErr)
	}
	if n := seamCalls(state); n != 2 {
		t.Fatalf("expected 2 snapshot calls (initial + verification), got %d", n)
	}
}

// led_animation: частичный снимок — BLOCKED, оборудование не изменено.
func TestLEDAnimation_BlockedOnPartialSnapshot(t *testing.T) {
	inst := openScenarioMock(t)

	state := newFakeLEDState()
	state.setAll(initialFixture)
	state.failRead(nodeFor(1, "red"), errors.New("EIO"))
	withSnapshotSeam(t, state.snapshot)

	sc := findScenario(t, "led_animation")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	status, details, _ := sc.Run(ctx, inst)
	if status != StatusBlocked {
		t.Fatalf("expected StatusBlocked on partial snapshot, got %s (details %q)", status, details)
	}
	if n := seamCalls(state); n != 1 {
		t.Fatalf("expected exactly 1 snapshot call on BLOCKED path, got %d", n)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
