package controller

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makePod builds a minimal Pod: the controller only passes Pods through to
// the analyzer and the evictor, so fields beyond the name are irrelevant.
func makePod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
		},
	}
}

// fakeSelector stands in for PodSelector: it serves a canned list of suitable
// Pods and records how it was used — WaitReady timeout, call counts and the
// ordered sequence of calls (so tests can check WaitReady precedes the first
// iteration). onSuitable, if set, runs inside SuitablePods (e.g. to cancel
// the context mid-loop).
type fakeSelector struct {
	pods []*corev1.Pod

	onSuitable func()

	mu           sync.Mutex
	waitReady    time.Duration
	waitReadyNum int
	suitableNum  int
	calls        []string
}

func (f *fakeSelector) WaitReady(timeout time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waitReady = timeout
	f.waitReadyNum++
	f.calls = append(f.calls, "WaitReady")
}

func (f *fakeSelector) SuitablePods() []*corev1.Pod {
	f.mu.Lock()
	f.suitableNum++
	f.calls = append(f.calls, "SuitablePods")
	hook := f.onSuitable
	f.mu.Unlock()

	if hook != nil {
		hook()
	}
	return f.pods
}

// fakeAnalyzer selects pods by name, mirroring the Python fake's contract.
type fakeAnalyzer struct {
	names map[string]bool
}

func (f fakeAnalyzer) SelectForEviction(_ context.Context, pod *corev1.Pod) bool {
	return f.names[pod.Name]
}

// fakeEvictor records handled pods instead of touching the API.
type fakeEvictor struct {
	handled []*corev1.Pod
}

func (f *fakeEvictor) Handle(_ context.Context, pod *corev1.Pod) {
	f.handled = append(f.handled, pod)
}

// logRecord is one captured slog entry.
type logRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// recordHandler captures slog records so tests can assert levels and messages.
type recordHandler struct {
	mu      sync.Mutex
	records []logRecord
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{level: r.Level, msg: r.Message, attrs: map[string]any{}}
	r.Attrs(func(a slog.Attr) bool {
		rec.attrs[a.Key] = a.Value.Any()
		return true
	})

	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, rec)
	return nil
}

func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordHandler) snapshot() []logRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]logRecord(nil), h.records...)
}

// newTestLogger builds a logger capturing every record.
func newTestLogger() (*slog.Logger, *recordHandler) {
	h := &recordHandler{}
	return slog.New(h), h
}

// findRecord returns the first record with the given level and exact message.
func findRecord(records []logRecord, level slog.Level, msg string) bool {
	for _, r := range records {
		if r.level == level && r.msg == msg {
			return true
		}
	}
	return false
}

// findAttrs returns the attributes of the first record with the given level
// and exact message.
func findAttrs(records []logRecord, level slog.Level, msg string) (map[string]any, bool) {
	for _, r := range records {
		if r.level == level && r.msg == msg {
			return r.attrs, true
		}
	}
	return nil, false
}

// runWithTimeout runs c.Run in a goroutine and fails the test if it does not
// return within timeout: a loop that ignores runOnce or ctx cancellation
// would otherwise hang the suite until the global test timeout.
func runWithTimeout(t *testing.T, c *Controller, ctx context.Context, timeout time.Duration) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("Run did not return within", timeout)
	}
}

// --- LoopBody ---------------------------------------------------------------

func TestLoopBodyHandlesOnlySelectedInOrder(t *testing.T) {
	pods := []*corev1.Pod{makePod("a"), makePod("b"), makePod("c")}
	evictor := &fakeEvictor{}
	log, _ := newTestLogger()

	c := New(&fakeSelector{pods: pods}, fakeAnalyzer{names: map[string]bool{"b": true, "c": true}}, evictor, time.Second, false, log)

	c.LoopBody(context.Background())

	assert.Equal(t, []*corev1.Pod{pods[1], pods[2]}, evictor.handled)
}

func TestLoopBodyNoSuitableDoesNothing(t *testing.T) {
	evictor := &fakeEvictor{}
	log, _ := newTestLogger()

	c := New(&fakeSelector{}, fakeAnalyzer{}, evictor, time.Second, false, log)

	c.LoopBody(context.Background())

	assert.Empty(t, evictor.handled)
}

func TestLoopBodyNoSelectedDoesNothing(t *testing.T) {
	pods := []*corev1.Pod{makePod("a"), makePod("b")}
	evictor := &fakeEvictor{}
	log, _ := newTestLogger()

	c := New(&fakeSelector{pods: pods}, fakeAnalyzer{names: map[string]bool{}}, evictor, time.Second, false, log)

	c.LoopBody(context.Background())

	assert.Empty(t, evictor.handled)
}

func TestLoopBodyLogsListed(t *testing.T) {
	pods := []*corev1.Pod{makePod("a"), makePod("b"), makePod("c")}
	log, handler := newTestLogger()

	c := New(&fakeSelector{pods: pods}, fakeAnalyzer{names: map[string]bool{"b": true, "c": true}}, &fakeEvictor{}, time.Second, false, log)

	c.LoopBody(context.Background())

	attrs, ok := findAttrs(handler.snapshot(), slog.LevelInfo, "Listed pods")
	require.True(t, ok, "expected an Info record with the listed/selected summary")
	// slog stores integers as int64 internally, so Any() yields int64.
	assert.Equal(t, int64(3), attrs["listed"], "the listed attribute must count the suitable Pods")
	assert.Equal(t, int64(2), attrs["selected"], "the selected attribute must count the selected Pods")
}

func TestLoopBodyLogsTimer(t *testing.T) {
	log, handler := newTestLogger()

	c := New(&fakeSelector{pods: []*corev1.Pod{makePod("a")}}, fakeAnalyzer{names: map[string]bool{"a": true}}, &fakeEvictor{}, time.Second, false, log)

	c.LoopBody(context.Background())

	attrs, ok := findAttrs(handler.snapshot(), slog.LevelWarn, "Loop body completed")
	require.True(t, ok, "expected a Warn record about the loop body duration, got %v", handler.snapshot())
	_, hasDuration := attrs["duration"]
	assert.True(t, hasDuration, "expected a duration attribute, got %v", attrs)
}

// --- Run ---------------------------------------------------------------------

func TestRunOnceSingleIteration(t *testing.T) {
	selector := &fakeSelector{pods: []*corev1.Pod{makePod("a")}}
	evictor := &fakeEvictor{}
	log, handler := newTestLogger()

	c := New(selector, fakeAnalyzer{names: map[string]bool{"a": true}}, evictor, time.Hour, true, log)

	runWithTimeout(t, c, context.Background(), 5*time.Second)

	assert.Equal(t, 1, selector.suitableNum, "runOnce must run exactly one iteration")
	assert.Equal(t, []*corev1.Pod{makePod("a")}, evictor.handled)
	assert.True(t, findRecord(handler.snapshot(), slog.LevelInfo, "Requested single run, stopping"),
		"expected an Info record about the single run stopping")
	for _, r := range handler.snapshot() {
		assert.NotContains(t, r.msg, "Loop delay, sleeping", "the run_once path must not log a sleep delay")
	}
}

func TestRunOnceWithNoPods(t *testing.T) {
	selector := &fakeSelector{} // no suitable Pods at all
	evictor := &fakeEvictor{}
	log, _ := newTestLogger()

	c := New(selector, fakeAnalyzer{}, evictor, time.Hour, true, log)

	runWithTimeout(t, c, context.Background(), 5*time.Second)

	assert.Equal(t, 1, selector.suitableNum, "an empty selector must still run exactly one iteration")
	assert.Empty(t, evictor.handled)
}

func TestRunRepeatsUntilCtxDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	selector := &fakeSelector{}
	iterations := 0
	selector.onSuitable = func() {
		iterations++
		if iterations == 2 {
			cancel()
		}
	}

	log, _ := newTestLogger()
	c := New(selector, fakeAnalyzer{}, &fakeEvictor{}, 10*time.Millisecond, false, log)

	runWithTimeout(t, c, ctx, 5*time.Second)

	assert.Equal(t, 2, selector.suitableNum, "Run must stop as soon as the context is cancelled")
}

func TestRunLogsLoopDelaySleep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	selector := &fakeSelector{pods: []*corev1.Pod{makePod("a")}}
	selector.onSuitable = cancel // cancel mid-first-iteration, like TestRunRepeatsUntilCtxDone

	log, handler := newTestLogger()
	c := New(selector, fakeAnalyzer{}, &fakeEvictor{}, 10*time.Millisecond, false, log)

	runWithTimeout(t, c, ctx, 5*time.Second)

	attrs, ok := findAttrs(handler.snapshot(), slog.LevelInfo, "Loop delay, sleeping")
	require.True(t, ok, "expected an Info record with the loop delay sleep phrase")
	assert.Equal(t, 10*time.Millisecond, attrs["duration"], "the duration attribute must carry the configured delay")
}

func TestRunCallsWaitReadyWithLoopDelay(t *testing.T) {
	selector := &fakeSelector{pods: []*corev1.Pod{makePod("a")}}
	log, handler := newTestLogger()

	c := New(selector, fakeAnalyzer{}, &fakeEvictor{}, 25*time.Millisecond, true, log)

	runWithTimeout(t, c, context.Background(), 5*time.Second)

	assert.Equal(t, 1, selector.waitReadyNum, "WaitReady must be called exactly once")
	assert.Equal(t, 25*time.Millisecond, selector.waitReady, "WaitReady must receive loopDelay")
	assert.Equal(t, []string{"WaitReady", "SuitablePods"}, selector.calls,
		"WaitReady must happen before the first iteration")
	assert.True(t, findRecord(handler.snapshot(), slog.LevelInfo, "Starting loop"),
		"expected an Info record about the loop starting")
}
