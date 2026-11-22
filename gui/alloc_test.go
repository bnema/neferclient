package gui

import (
	"runtime"
	"strings"
	"testing"
)

// assertNoAllocs fails when fn, run 100 times, allocates in a stack that
// passes through a function whose name contains scope and through no mock.
//
// The generated mocks and testify allocate on every call, so
// testing.AllocsPerRun cannot reach 0 here. The heap profile keeps the stack
// of every allocation instead. Counts are totals, not per run: the tiny
// allocator profiles one sample per 16-byte block, so a small allocation per
// run shows up only a few times. Never call it from a parallel test: it sets
// the process-wide runtime.MemProfileRate (restored on return).
func assertNoAllocs(t *testing.T, name, scope string, fn func()) {
	t.Helper()
	old := runtime.MemProfileRate
	runtime.MemProfileRate = 1
	defer func() { runtime.MemProfileRate = old }()
	fn() // warm up: reused buffers grow once
	before := heapByStack()
	for range 100 {
		fn()
	}
	var n int64
	var bad strings.Builder
	for stack, objs := range heapByStack() {
		d := objs - before[stack]
		if d <= 0 || !strings.Contains(stack, scope) || throughMock(stack) {
			continue
		}
		n += d
		bad.WriteString("\n--- ")
		bad.WriteString(strings.ReplaceAll(stack, "\n", "\n    "))
	}
	if n > 0 {
		t.Errorf("%s: %d allocations over 100 runs at:%s", name, n, bad.String())
	}
}

// heapByStack returns the cumulative allocated objects per heap profile
// stack, keyed by the stack's function names.
func heapByStack() map[string]int64 {
	runtime.GC() // the profile publishes allocations after a GC cycle
	runtime.GC()
	n, _ := runtime.MemProfile(nil, true)
	var recs []runtime.MemProfileRecord
	for {
		recs = make([]runtime.MemProfileRecord, n+64)
		var ok bool
		if n, ok = runtime.MemProfile(recs, true); ok {
			recs = recs[:n]
			break
		}
	}
	out := make(map[string]int64, len(recs))
	for _, r := range recs {
		var b strings.Builder
		frames := runtime.CallersFrames(r.Stack())
		for more := true; more; {
			var f runtime.Frame
			f, more = frames.Next()
			b.WriteString(f.Function)
			b.WriteByte('\n')
		}
		out[b.String()] += r.AllocObjects
	}
	return out
}

// throughMock reports a stack that passes through testify or a generated mock.
func throughMock(stack string) bool {
	return strings.Contains(stack, "github.com/stretchr/testify") ||
		strings.Contains(stack, "gui.(*mock") ||
		strings.Contains(stack, "bnema.dev/neferclient/mocks")
}
