package gui

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
)

const testID neferclient.SurfaceID = 3

// harness wires a Surface to generated mocks. Renderers are built from rs in
// order; each render hands out the next queued frame.
type harness struct {
	t       *testing.T
	conn    *mockfdWatcher
	cur     *mockcursorSetter
	surf    *mockwlSurface
	s       *Surface[int]
	fb      *neferclient.Feedback
	rs      []*mockrenderer
	cfgs    []nefergui.RendererConfig
	frames  []nefergui.Output
	renders int
}

func newHarness(t *testing.T, cfg Config, renderers int) *harness {
	h := &harness{t: t, conn: newMockfdWatcher(t), cur: newMockcursorSetter(t), surf: newMockwlSurface(t)}
	h.surf.EXPECT().ID().Return(testID).Maybe()
	h.surf.EXPECT().Size().Return(800, 600, 1.5).Maybe()
	h.surf.EXPECT().Feedback().RunAndReturn(func() *neferclient.Feedback { return h.fb }).Maybe()
	for range renderers {
		r := newMockrenderer(t)
		r.EXPECT().Resize(mock.Anything, mock.Anything, mock.Anything).Maybe()
		r.EXPECT().Invalidate().Maybe()
		r.EXPECT().Pending().Return(false).Maybe()
		r.EXPECT().Deadline().Return(time.Time{}, false).Maybe()
		h.rs = append(h.rs, r)
	}
	h.s = newSurface[int](h.conn, h.cur, h.surf, cfg)
	h.s.newRenderer = func(rc nefergui.RendererConfig) (renderer, func(*nefergui.Output) (bool, error), error) {
		require.Less(t, len(h.cfgs), len(h.rs), "unexpected renderer build")
		h.cfgs = append(h.cfgs, rc)
		return h.rs[len(h.cfgs)-1], h.render, nil
	}
	return h
}

func (h *harness) render(out *nefergui.Output) (bool, error) {
	h.renders++
	if len(h.frames) == 0 {
		return false, nil
	}
	*out, h.frames = h.frames[0], h.frames[1:]
	return true, nil
}

func feedback(dev uint64) *neferclient.Feedback {
	return &neferclient.Feedback{MainDevice: dev, Formats: []neferclient.Format{{FourCC: 0x34325258}, {FourCC: 0x34325241, Modifier: 1}}}
}

// built returns a harness with its first renderer built.
func built(t *testing.T, cfg Config, renderers int) *harness {
	h := newHarness(t, cfg, renderers)
	h.fb = feedback(1)
	h.s.Configure(800, 600)
	require.Len(t, h.cfgs, 1)
	return h
}

func newBufferFrame(buffer uint64, fd int) nefergui.Output {
	return nefergui.Output{
		Buffer: buffer, NewBuffer: true, Width: 1200, Height: 900, FourCC: 0x34325258, PlaneCount: 1,
		Planes: [4]nefergui.Plane{{FD: 40, Stride: 4800}}, ReleaseFD: fd,
	}
}

func (h *harness) expectPresent() {
	h.surf.EXPECT().Present(mock.Anything).Return(nil)
}

func TestSurfaceNoBuildBeforeConfigureAndFeedback(t *testing.T) {
	h := newHarness(t, Config{}, 1)
	h.fb = feedback(1)
	h.s.FeedbackDone() // feedback but not configured
	assert.Empty(t, h.cfgs)
	assert.Nil(t, h.s.Wake())
	require.NoError(t, h.s.Draw())

	h2 := newHarness(t, Config{}, 1)
	h2.s.Configure(800, 600) // configured but no feedback
	assert.Empty(t, h2.cfgs)
	h2.fb = feedback(1)
	h2.s.FeedbackDone()
	assert.Len(t, h2.cfgs, 1)
}

func TestSurfaceBuildResizesZoomed(t *testing.T) {
	h := newHarness(t, Config{Zoom: 2, Renderer: nefergui.RendererConfig{Styles: "a.css", Transparent: true}}, 1)
	r := h.rs[0]
	r.ExpectedCalls = nil
	r.EXPECT().Resize(400, 300, 3.0).Once()
	r.EXPECT().Invalidate().Once()
	h.fb = feedback(7)
	h.s.Configure(800, 600)
	require.Len(t, h.cfgs, 1)
	assert.Equal(t, nefergui.RendererConfig{MainDevice: 7, Styles: "a.css", Transparent: true,
		Formats: []nefergui.Format{{FourCC: 0x34325258}, {FourCC: 0x34325241, Modifier: 1}}}, h.cfgs[0])
}

func TestSurfaceEqualFeedbackDoesNotRebuild(t *testing.T) {
	h := built(t, Config{}, 1)
	h.fb = feedback(1) // a new round with the same content
	h.s.FeedbackDone()
	h.s.FeedbackDone()
	assert.Len(t, h.cfgs, 1)
}

func TestSurfaceChangedFeedbackRebuilds(t *testing.T) {
	h := built(t, Config{}, 2)
	h.frames = []nefergui.Output{newBufferFrame(1, 50)}
	h.surf.EXPECT().ImportBuffer(uint64(1), mock.Anything).Return(nil)
	h.conn.EXPECT().WatchFD(50, uint64(testID)<<32|1).Return(nil)
	h.expectPresent()
	require.NoError(t, h.s.Draw())

	mock.InOrder(
		h.conn.EXPECT().UnwatchFD(50).Return(nil).Call,
		h.surf.EXPECT().DestroyImports().Return(nil).Call,
		h.rs[0].EXPECT().Close().Return(nil).Call,
	)
	h.fb = feedback(2)
	h.s.FeedbackDone()
	require.Len(t, h.cfgs, 2)
	assert.Equal(t, uint64(2), h.cfgs[1].MainDevice)
	assert.Same(t, h.rs[1], h.s.r)
	require.NoError(t, h.s.Draw())
}

func TestSurfaceSecondConfigureKeepsGateClosed(t *testing.T) {
	h := built(t, Config{}, 1)
	h.frames = []nefergui.Output{{Buffer: 1}, {Buffer: 1}}
	h.expectPresent()
	require.NoError(t, h.s.Draw())
	assert.Equal(t, 1, h.renders)

	h.s.Configure(800, 600)
	require.NoError(t, h.s.Draw())
	assert.Equal(t, 1, h.renders, "no render before Frame")

	h.s.Frame()
	require.NoError(t, h.s.Draw())
	assert.Equal(t, 2, h.renders)
}

func TestSurfaceRetiredBuffer(t *testing.T) {
	h := built(t, Config{}, 1)
	h.frames = []nefergui.Output{{Buffer: 2, Retired: []nefergui.Retired{{Buffer: 1, ReleaseFD: 50}}}}
	mock.InOrder(
		h.conn.EXPECT().UnwatchFD(50).Return(nil).Call,
		h.surf.EXPECT().DestroyBuffer(uint64(1)).Return(nil).Call,
		h.surf.EXPECT().DestroyTimeline(uint64(1)).Return(nil).Call,
		h.surf.EXPECT().Present(mock.Anything).Return(nil).Call,
	)
	require.NoError(t, h.s.Draw())
}

func TestSurfaceNewBufferImportsThenWatches(t *testing.T) {
	h := built(t, Config{}, 1)
	h.frames = []nefergui.Output{newBufferFrame(1, 50)}
	mock.InOrder(
		h.surf.EXPECT().ImportBuffer(uint64(1), &neferclient.Buffer{
			Width: 1200, Height: 900, FourCC: 0x34325258, PlaneCount: 1,
			Planes: [4]neferclient.Plane{{FD: 40, Stride: 4800}},
		}).Return(nil).Call,
		h.conn.EXPECT().WatchFD(50, uint64(testID)<<32|1).Return(nil).Call,
		h.surf.EXPECT().Present(mock.Anything).Return(nil).Call,
	)
	require.NoError(t, h.s.Draw())
}

func TestSurfaceBufferIDTooLarge(t *testing.T) {
	h := built(t, Config{}, 1)
	h.frames = []nefergui.Output{newBufferFrame(1<<32, 50)}
	assert.ErrorContains(t, h.s.Draw(), "32-bit")
}

func TestSurfaceAcquireTimelineImportedOnce(t *testing.T) {
	h := built(t, Config{}, 1)
	acq := nefergui.Timeline{ID: 100, FD: 60}
	h.frames = []nefergui.Output{
		{Buffer: 1, NewTimelines: true, Acquire: acq, Release: nefergui.Timeline{ID: 1, FD: 61}},
		{Buffer: 2, NewTimelines: true, Acquire: acq, Release: nefergui.Timeline{ID: 2, FD: 62}},
	}
	h.surf.EXPECT().ImportTimeline(uint64(100), 60).Return(nil).Once()
	h.surf.EXPECT().ImportTimeline(uint64(1), 61).Return(nil).Once()
	h.surf.EXPECT().ImportTimeline(uint64(2), 62).Return(nil).Once()
	h.expectPresent()
	require.NoError(t, h.s.Draw())
	h.s.Frame()
	require.NoError(t, h.s.Draw())
}

func TestSurfaceFDReady(t *testing.T) {
	h := built(t, Config{}, 1)
	h.s.FDReady(uint64(testID+1)<<32 | 1) // another surface: no Released call
	h.s.FDReady(1)                        // a raw id: no Released call
	h.rs[0].EXPECT().Released(uint64(1)).Return(nil).Once()
	h.s.FDReady(uint64(testID)<<32 | 1)
	require.NoError(t, h.s.Draw())
}

func TestSurfaceReleasedErrorReturnedByDraw(t *testing.T) {
	h := built(t, Config{}, 1)
	boom := errors.New("boom")
	h.rs[0].EXPECT().Released(uint64(1)).Return(boom).Once()
	h.rs[0].EXPECT().Released(uint64(2)).Return(errors.New("second")).Once()
	h.s.FDReady(uint64(testID)<<32 | 1)
	h.s.FDReady(uint64(testID)<<32 | 2)
	err := h.s.Draw()
	require.ErrorIs(t, err, boom, "the first error wins")
	assert.Zero(t, h.renders)
	assert.ErrorIs(t, h.s.Draw(), boom)
}

func TestSurfaceOpaqueFollowsTransparent(t *testing.T) {
	for _, transparent := range []bool{false, true} {
		h := built(t, Config{Renderer: nefergui.RendererConfig{Transparent: transparent}}, 1)
		h.frames = []nefergui.Output{{Buffer: 1, Damage: []nefergui.Rect{{X: 1, Y: 2, Width: 3, Height: 4}}}}
		h.surf.EXPECT().Present(mock.Anything).RunAndReturn(func(p *neferclient.Present) error {
			assert.Equal(t, !transparent, p.Opaque)
			assert.Equal(t, []neferclient.Rect{{X: 1, Y: 2, Width: 3, Height: 4}}, p.Damage)
			return nil
		}).Once()
		require.NoError(t, h.s.Draw())
	}
}

func fired(c <-chan time.Time, within time.Duration) bool {
	select {
	case <-c:
		return true
	case <-time.After(within):
		return false
	}
}

func TestSurfaceTimer(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		h := built(t, Config{}, 1)
		h.rs[0].ExpectedCalls = nil
		h.rs[0].EXPECT().Pending().Return(true)
		require.NoError(t, h.s.Draw())
		assert.True(t, fired(h.s.Timer(), time.Second))
	})
	t.Run("deadline", func(t *testing.T) {
		h := built(t, Config{}, 1)
		h.rs[0].ExpectedCalls = nil
		h.rs[0].EXPECT().Pending().Return(false)
		h.rs[0].EXPECT().Deadline().Return(time.Now().Add(5*time.Millisecond), true)
		require.NoError(t, h.s.Draw())
		assert.True(t, fired(h.s.Timer(), time.Second))
	})
	t.Run("stopped", func(t *testing.T) {
		h := built(t, Config{}, 1)
		h.rs[0].ExpectedCalls = nil
		h.rs[0].EXPECT().Pending().Return(true).Once()
		require.NoError(t, h.s.Draw()) // armed for 2 ms
		h.rs[0].EXPECT().Pending().Return(false)
		h.rs[0].EXPECT().Deadline().Return(time.Time{}, false)
		require.NoError(t, h.s.Draw()) // nothing to wait for: stopped
		assert.False(t, fired(h.s.Timer(), 30*time.Millisecond))
	})
}

func TestSurfaceStalledRenderDoesNotSpin(t *testing.T) {
	h := built(t, Config{}, 1)
	r := h.rs[0]
	r.ExpectedCalls = nil
	r.EXPECT().Pending().Return(false)
	r.EXPECT().Deadline().Return(time.Now().Add(-time.Millisecond), true) // due: a frame-paced animation
	require.NoError(t, h.s.Draw())                                        // no free buffer: nothing built
	assert.Equal(t, 1, h.renders)
	assert.False(t, fired(h.s.Timer(), 30*time.Millisecond), "a due deadline after a stall must not fire")

	r.EXPECT().Released(uint64(1)).Return(nil).Once()
	h.s.FDReady(uint64(testID)<<32 | 1) // the buffer came back
	h.frames = []nefergui.Output{{Buffer: 1}}
	h.expectPresent()
	require.NoError(t, h.s.Draw())
	assert.Equal(t, 2, h.renders)
}

func TestSurfaceDrawErrorIsFatal(t *testing.T) {
	h := built(t, Config{}, 1)
	boom := errors.New("boom")
	h.s.render = func(*nefergui.Output) (bool, error) { return false, boom }
	require.ErrorIs(t, h.s.Draw(), boom)
	h.s.render = h.render
	require.ErrorIs(t, h.s.Draw(), boom)
	assert.Zero(t, h.renders)

	h2 := built(t, Config{}, 1)
	h2.frames = []nefergui.Output{{Buffer: 1}, {Buffer: 1}}
	h2.surf.EXPECT().Present(mock.Anything).Return(boom).Once()
	require.ErrorIs(t, h2.s.Draw(), boom)
	h2.s.Frame()
	require.ErrorIs(t, h2.s.Draw(), boom)
	assert.Equal(t, 1, h2.renders)
}

func TestSurfaceClose(t *testing.T) {
	h := built(t, Config{}, 1)
	h.surf.EXPECT().DestroyImports().Return(nil).Once()
	h.rs[0].EXPECT().Close().Return(nil).Once()
	h.surf.EXPECT().Close().Return(nil).Once()
	require.NoError(t, h.s.Close())
	assert.Nil(t, h.s.Wake())
}

func TestSurfaceCloseAfterConn(t *testing.T) {
	h := built(t, Config{}, 1)
	h.rs[0].EXPECT().Close().Return(nil).Once()
	require.NoError(t, h.s.CloseAfterConn())
	require.NoError(t, h.s.CloseAfterConn())
}

func TestSurfaceConsumedKeyDoesNotReachInput(t *testing.T) {
	var seen *neferclient.KeyEvent
	h := built(t, Config{OnKey: func(ev *neferclient.KeyEvent) bool { seen = ev; return ev.Keysym == 0x61 }}, 1)
	a := neferclient.KeyEvent{Keysym: 0x61, Pressed: true}
	h.s.Key(&a) // consumed: no Input call (the mock would fail)
	assert.Same(t, &a, seen)

	h.rs[0].EXPECT().Input(mock.MatchedBy(func(in *nefergui.Input) bool {
		return in.Kind == nefergui.InputKey && in.Keysym == 0x62
	})).Return(true).Once()
	b := neferclient.KeyEvent{Keysym: 0x62, Pressed: true}
	h.s.Key(&b)
}

func TestSurfaceConsumedPointerDoesNotReachInput(t *testing.T) {
	h := built(t, Config{OnPointer: func(*neferclient.PointerEvent) bool { return true }}, 1)
	h.s.Pointer(&neferclient.PointerEvent{Kind: neferclient.PointerMotion})
}

func TestSurfaceOnInput(t *testing.T) {
	var got []nefergui.Input
	h := built(t, Config{Zoom: 2, OnInput: func(in *nefergui.Input) bool {
		got = append(got, *in)
		return in.Kind == nefergui.InputPointerMotion
	}}, 1)
	r := h.rs[0]
	r.ExpectedCalls = nil
	mock.InOrder(
		r.EXPECT().Invalidate().Call.Once(), // OnInput returned true
		r.EXPECT().Input(mock.MatchedBy(func(in *nefergui.Input) bool {
			return in.Kind == nefergui.InputPointerMotion && in.X == 5
		})).Return(true).Call.Once(),
		r.EXPECT().Input(mock.MatchedBy(func(in *nefergui.Input) bool {
			return in.Kind == nefergui.InputPointerLeave
		})).Return(false).Call.Once(),
	)
	h.s.Pointer(&neferclient.PointerEvent{Kind: neferclient.PointerMotion, X: 10})
	h.cur.EXPECT().SetCursor(mock.Anything).Return(nil).Maybe()
	h.s.Pointer(&neferclient.PointerEvent{Kind: neferclient.PointerLeave})
	require.Len(t, got, 2)
	assert.Equal(t, nefergui.Input{Kind: nefergui.InputPointerMotion, X: 5}, got[0])
}

func TestSurfacePressCarriesModifiers(t *testing.T) {
	h := built(t, Config{}, 1)
	h.s.ModifiersChanged(neferclient.ModShift | neferclient.ModCapsLock)
	h.rs[0].EXPECT().Input(mock.MatchedBy(func(in *nefergui.Input) bool {
		return in.Kind == nefergui.InputPointerPress && in.Modifiers == nefergui.ModShift|nefergui.ModCapsLock
	})).Return(true).Once()
	h.s.Pointer(&neferclient.PointerEvent{Kind: neferclient.PointerButton, Button: 272, Pressed: true})
}

func TestSurfaceKeyboardFocus(t *testing.T) {
	h := built(t, Config{}, 1)
	mock.InOrder(
		h.rs[0].EXPECT().Input(&nefergui.Input{Kind: nefergui.InputFocusIn}).Return(true).Call.Once(),
		h.rs[0].EXPECT().Input(&nefergui.Input{Kind: nefergui.InputFocusOut}).Return(true).Call.Once(),
	)
	h.s.KeyboardFocus(true)
	h.s.KeyboardFocus(false)
}

func TestSurfaceEventsDroppedWithoutRenderer(t *testing.T) {
	h := newHarness(t, Config{}, 0)
	h.s.Key(&neferclient.KeyEvent{Keysym: 0x61})
	h.s.KeyboardFocus(true)
	h.s.Pointer(&neferclient.PointerEvent{Kind: neferclient.PointerMotion})
}

func TestSurfaceCursor(t *testing.T) {
	h := built(t, Config{}, 1)
	h.rs[0].EXPECT().Input(mock.Anything).Return(true).Maybe()
	h.expectPresent()
	draw := func(c nefergui.Cursor) {
		t.Helper()
		h.frames = []nefergui.Output{{Buffer: 1, Cursor: c}}
		h.s.Frame()
		require.NoError(t, h.s.Draw())
	}
	enter := &neferclient.PointerEvent{Kind: neferclient.PointerEnter}
	leave := &neferclient.PointerEvent{Kind: neferclient.PointerLeave}
	mock.InOrder(
		h.cur.EXPECT().SetCursor(neferclient.CursorText).Return(nil).Call.Once(),    // enter: the shape already drawn
		h.cur.EXPECT().SetCursor(neferclient.CursorPointer).Return(nil).Call.Once(), // changed while inside
		h.cur.EXPECT().SetCursor(neferclient.CursorDefault).Return(nil).Call.Once(), // re-enter over blank
	)
	draw(nefergui.CursorText) // outside: not sent, but remembered
	h.s.Pointer(enter)
	draw(nefergui.CursorText) // unchanged: not sent
	draw(nefergui.CursorPointer)
	h.s.Pointer(leave)
	draw(nefergui.CursorDefault) // outside: not sent
	h.s.Pointer(enter)
	draw(nefergui.CursorDefault) // already sent on enter
}

func TestSurfaceInputRegion(t *testing.T) {
	h := built(t, Config{InputRegion: true}, 1)
	rects := []nefergui.Rect{{X: 1, Y: 2, Width: 3, Height: 4}}
	want := []neferclient.Rect{{X: 1, Y: 2, Width: 3, Height: 4}}
	h.frames = []nefergui.Output{
		{Buffer: 1, InputRects: rects}, // unchanged: not sent
		{Buffer: 1, InputRects: rects, InputRectsChanged: true},
		{Buffer: 1, InputRects: []nefergui.Rect{}, InputRectsChanged: true},
		{Buffer: 1, InputRectsChanged: true},
	}
	present := h.surf.EXPECT().Present(mock.Anything).Return(nil).Call.Once()
	mock.InOrder(
		present,
		h.surf.EXPECT().SetInputRegion(want).Return(nil).Call.Once(),
		h.surf.EXPECT().Present(mock.Anything).Return(nil).Call.Once(), // the region is set before the commit
		h.surf.EXPECT().SetInputRegion([]neferclient.Rect{}).Return(nil).Call.Once(),
		h.surf.EXPECT().Present(mock.Anything).Return(nil).Call.Once(),
		h.surf.EXPECT().SetInputRegion([]neferclient.Rect(nil)).Return(nil).Call.Once(),
		h.surf.EXPECT().Present(mock.Anything).Return(nil).Call.Once(),
	)
	for range 4 {
		require.NoError(t, h.s.Draw())
		h.s.Frame()
	}
}

func TestSurfaceInputRegionErrorIsFatal(t *testing.T) {
	h := built(t, Config{InputRegion: true}, 1)
	boom := errors.New("boom")
	h.frames = []nefergui.Output{{Buffer: 1, InputRectsChanged: true}, {Buffer: 1, InputRectsChanged: true}}
	h.surf.EXPECT().SetInputRegion([]neferclient.Rect(nil)).Return(boom).Once()
	require.ErrorIs(t, h.s.Draw(), boom) // no Present: the frame is not committed
	h.s.Frame()
	require.ErrorIs(t, h.s.Draw(), boom)
	assert.Equal(t, 1, h.renders)
}

func TestSurfaceInputRegionOff(t *testing.T) {
	h := built(t, Config{}, 1)
	h.expectPresent()
	h.frames = []nefergui.Output{{Buffer: 1, InputRectsChanged: true}}
	require.NoError(t, h.s.Draw()) // no SetInputRegion call
}

// allocsOutsideMocks runs fn runs times and returns the total number of
// profiled objects Surface allocated, outside the generated mocks and
// testify. The total is not divided by runs: the tiny allocator profiles one
// sample per 16-byte block, so a small allocation per run shows up only a few
// times. testify records
// every call (caller info, argument diffs), so testing.AllocsPerRun would
// count the mocks; the heap profile keeps the stack of every allocation, and
// only stacks through Surface and not through a mock
// count (the runtime and the profiler itself allocate too).
func allocsOutsideMocks(t *testing.T, runs int, fn func()) int64 {
	t.Helper()
	old := runtime.MemProfileRate
	runtime.MemProfileRate = 1
	defer func() { runtime.MemProfileRate = old }()
	before := heapByStack()
	for range runs {
		fn()
	}
	after := heapByStack()
	var n int64
	for stack, objs := range after {
		if d := objs - before[stack]; d > 0 && strings.Contains(stack, "gui.(*Surface[") && !throughMock(stack) {
			n += d
			t.Logf("allocation outside mocks:\n%s", stack)
		}
	}
	return n
}

// heapByStack returns the cumulative allocated objects of each heap profile
// stack, as text.
func heapByStack() map[string]int64 {
	runtime.GC() // the profile publishes allocations after a GC cycle
	runtime.GC()
	var recs []runtime.MemProfileRecord
	n, _ := runtime.MemProfile(nil, true)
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
		for {
			f, more := frames.Next()
			b.WriteString(f.Function)
			b.WriteByte('\n')
			if !more {
				break
			}
		}
		out[b.String()] += r.AllocObjects
	}
	return out
}

func throughMock(stack string) bool {
	return strings.Contains(stack, "github.com/stretchr/testify") || strings.Contains(stack, "gui.(*mock")
}

// TestAllocSurface checks that the steady-state paths of Surface allocate
// nothing outside the mocks they call.
func TestAllocSurface(t *testing.T) {
	skipUnderRace(t)
	h := built(t, Config{InputRegion: true, OnInput: func(*nefergui.Input) bool { return false }}, 1)
	r, surf := h.rs[0], h.surf
	r.EXPECT().Input(mock.Anything).Return(true)
	r.EXPECT().Released(mock.Anything).Return(nil)
	surf.EXPECT().Present(mock.Anything).Return(nil)
	frame := nefergui.Output{Buffer: 1, Damage: []nefergui.Rect{{Width: 4, Height: 4}}}
	presenting := func(out *nefergui.Output) (bool, error) { *out = frame; return true, nil }
	idle := func(*nefergui.Output) (bool, error) { return false, nil }
	pev := neferclient.PointerEvent{Kind: neferclient.PointerAxis, DY: 3, Source: neferclient.AxisSourceFinger}
	press := neferclient.PointerEvent{Kind: neferclient.PointerButton, Pressed: true}
	kev := neferclient.KeyEvent{Keysym: 0x61, Text: []byte("a"), Pressed: true}
	h.s.ModifiersChanged(neferclient.ModShift)
	watch := uint64(testID)<<32 | 1

	cases := []struct {
		name string
		run  func()
	}{
		{"draw no change",
			func() { h.s.render = idle; _ = h.s.Draw() }},
		{"present without a new buffer",
			func() { h.s.render = presenting; h.s.Frame(); _ = h.s.Draw() }},
		{"pointer",
			func() { h.s.Pointer(&pev); h.s.Pointer(&press) }},
		{"key",
			func() { h.s.Key(&kev) }},
		{"fdready",
			func() { h.s.FDReady(watch) }},
	}
	for _, c := range cases {
		c.run() // warm up: grow reused buffers once
		assert.Zero(t, allocsOutsideMocks(t, 100, c.run), c.name)
	}
	require.NoError(t, h.s.Draw())
}
