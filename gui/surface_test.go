package gui

import (
	"errors"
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
	surf    *mockwlSurface
	s       *Surface[int]
	fb      *neferclient.Feedback
	rs      []*mockrenderer
	cfgs    []nefergui.RendererConfig
	frames  []nefergui.Output
	renders int
}

func newHarness(t *testing.T, cfg Config, renderers int) *harness {
	h := &harness{t: t, conn: newMockfdWatcher(t), surf: newMockwlSurface(t)}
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
	h.s = newSurface[int](h.conn, h.surf, cfg)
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
