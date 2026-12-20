package neferclient_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/capture"
)

const (
	outputSrcIface      = "ext_output_image_capture_source_manager_v1"
	captureOutputGlobal = 20
)

func newOutputCap(t *testing.T, w, h uint32) (*neferclient.Conn, *captureServer, *capture.OutputCapturer) {
	t.Helper()
	c, srv := connectWire(t, []wireGlobal{{captureOutputGlobal, outputIface, 4}, {srcMgrGlobal, outputSrcIface, 1},
		{copyMgrGlobal, copyMgrIface, 1}, {shmGlobal, shmIface, 2}},
		map[uint32]outputSpec{captureOutputGlobal: {"CAPTURE-1", 1, int32(w), int32(h)}})
	cs := installCaptureServer(t, srv, w, h, fmtARGB)
	cp, err := capture.NewOutputCapturer(c, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cp.Close() })
	cs.mu.Lock()
	cs.srcMgr, cs.copyMgr, cs.shm = srv.waitBound(srcMgrGlobal), srv.waitBound(copyMgrGlobal), srv.waitBound(shmGlobal)
	cs.mu.Unlock()
	require.NotNil(t, c.OutputProxy(captureOutputGlobal))
	return c, cs, cp
}

func TestOutputCaptureReady(t *testing.T) {
	c, cs, cp := newOutputCap(t, 5, 3)
	var dst capture.Frame
	require.NoError(t, cp.Capture(capCtx(t), captureOutputGlobal, &dst))
	require.Equal(t, 5, dst.Width)
	require.Equal(t, 3, dst.Height)
	require.Equal(t, 20, dst.Stride)
	require.Equal(t, uint32(fmtARGB), dst.Format)
	require.Len(t, dst.Pix, 60)
	for i, b := range dst.Pix {
		require.Equal(t, pattern(i), b, "byte %d", i)
	}
	require.Equal(t, 1, cs.count(cs.srcMgr.id, 0), "create_source")
	cs.mu.Lock()
	target, options := cs.sourceTarget, cs.sessionOptions
	cs.mu.Unlock()
	require.Equal(t, c.OutputProxy(captureOutputGlobal).ID(), target)
	require.Zero(t, options, "no cursor")
}

func TestOutputCaptureStopped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove bool
		want   error
	}{
		{"present", false, capture.ErrStopped}, {"removed", true, capture.ErrGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, cs, cp := newOutputCap(t, 2, 2)
			cs.setCapture(func(fr uint32, _ int) {
				if tc.remove {
					cs.srv.remove(captureOutputGlobal)
				}
				cs.srv.write(frame(fr, 4, appendU32(nil, 2))) // failed(stopped)
			})
			var dst capture.Frame
			require.ErrorIs(t, cp.Capture(capCtx(t), captureOutputGlobal, &dst), tc.want)
			if tc.remove {
				require.Nil(t, c.OutputProxy(captureOutputGlobal))
			}
		})
	}
}

func TestOutputCaptureUnknownGlobal(t *testing.T) {
	c, cs, cp := newOutputCap(t, 2, 2)
	var dst capture.Frame
	require.ErrorIs(t, cp.Capture(capCtx(t), 999, &dst), capture.ErrGone)
	require.NoError(t, c.Roundtrip())
	require.Zero(t, cs.count(cs.srcMgr.id, 0))
	require.Zero(t, cs.count(cs.copyMgr.id, 0))
}

func TestOutputCaptureQueuedRemoval(t *testing.T) {
	c, cs, cp := newOutputCap(t, 2, 2)
	cs.srv.remove(captureOutputGlobal)
	require.NoError(t, c.Roundtrip())
	require.NotNil(t, c.OutputProxy(captureOutputGlobal), "removal is still queued")
	var dst capture.Frame
	require.ErrorIs(t, cp.Capture(capCtx(t), captureOutputGlobal, &dst), capture.ErrGone)
	require.NoError(t, c.Roundtrip())
	require.Zero(t, cs.count(cs.srcMgr.id, 0))
	require.Zero(t, cs.count(cs.copyMgr.id, 0))
}

func TestOutputCapturerMissingGlobal(t *testing.T) {
	c, _ := connectWire(t, nil, nil)
	cp, err := capture.NewOutputCapturer(c, nil)
	require.Nil(t, cp)
	require.ErrorIs(t, err, capture.ErrUnsupported)
	var ce *neferclient.CapabilityError
	require.ErrorAs(t, err, &ce)
	require.Equal(t, outputSrcIface, ce.Name)
}

func TestAllocOutputCapture(t *testing.T) {
	skipUnderRace(t)
	// The three per-capture protocol objects and their destruction already
	// allocate in the toplevel path. Output capture must add zero allocations
	// to that baseline, including when reusing a larger pixel buffer.
	for _, size := range [][2]uint32{{16, 16}, {256, 128}} {
		w, h := size[0], size[1]
		_, _, cp := newOutputCap(t, w, h)
		var dst capture.Frame
		ctx := context.Background()
		for range 2 {
			require.NoError(t, cp.Capture(ctx, captureOutputGlobal, &dst))
		}
		allocs := testing.AllocsPerRun(20, func() {
			if err := cp.Capture(ctx, captureOutputGlobal, &dst); err != nil {
				t.Fatal(err)
			}
		})
		require.LessOrEqual(t, allocs, 12.0, "protocol objects only (%dx%d)", w, h)
	}
}

func TestOutputProxyWaitsForDone(t *testing.T) {
	c, srv := connectWire(t, []wireGlobal{{captureOutputGlobal, outputIface, 4}}, nil)
	out := srv.waitBound(captureOutputGlobal)
	require.Nil(t, c.OutputProxy(captureOutputGlobal))
	srv.write(frame(out.id, 2, nil)) // wl_output.done
	require.NoError(t, c.Roundtrip())
	require.Nil(t, c.OutputProxy(captureOutputGlobal), "queued events are not yet applied")
	require.NoError(t, c.Dispatch(nil))
	require.Equal(t, out.id, c.OutputProxy(captureOutputGlobal).ID())
}
