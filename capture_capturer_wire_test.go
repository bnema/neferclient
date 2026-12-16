package neferclient_test

import (
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/capture"
)

const (
	srcMgrIface  = "ext_foreign_toplevel_image_capture_source_manager_v1"
	copyMgrIface = "ext_image_copy_capture_manager_v1"
	shmIface     = "wl_shm"

	srcMgrGlobal  = 10
	copyMgrGlobal = 11
	shmGlobal     = 12

	fmtARGB = 0
	fmtXRGB = 1
)

type reqKey struct {
	obj uint32
	op  uint16
}

// captureServer plays the compositor side of a toplevel capture over the
// wireServer hook: it answers create_session with the constraints, and
// capture with a pixel pattern written into the client's shm memory.
type captureServer struct {
	srv                  *wireServer
	srcMgr, copyMgr, shm boundObject
	width, height        uint32
	formats              []uint32
	mu                   sync.Mutex
	reqs                 []reqKey
	pools                map[uint32][]byte // pool id -> mapping
	bufs                 map[uint32][]byte // wl_buffer id -> its memory
	frameBuf             map[uint32]uint32
	captures             int
}

func pattern(i int) byte { return byte(i*7 + 3) }

// installCaptureServer sets the hook; call it right after connecting and
// before creating the Capturer so no bind request is missed.
func installCaptureServer(t *testing.T, srv *wireServer, w, h uint32, formats ...uint32) *captureServer {
	t.Helper()
	cs := &captureServer{srv: srv, width: w, height: h, formats: formats,
		pools: map[uint32][]byte{}, bufs: map[uint32][]byte{},
		frameBuf: map[uint32]uint32{}}
	srv.keepRequestFDs(t)
	srv.mu.Lock()
	srv.hook = cs.handle
	srv.mu.Unlock()
	t.Cleanup(func() {
		cs.mu.Lock()
		defer cs.mu.Unlock()
		for _, m := range cs.pools {
			_ = unix.Munmap(m)
		}
	})
	return cs
}

func (cs *captureServer) count(obj uint32, op uint16) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	n := 0
	for _, r := range cs.reqs {
		if r.obj == obj && r.op == op {
			n++
		}
	}
	return n
}

// handle runs on the wire server's goroutine for every request.
func (cs *captureServer) handle(obj uint32, op uint16, body []byte) {
	cs.mu.Lock()
	cs.reqs = append(cs.reqs, reqKey{obj, op})
	cs.mu.Unlock()
	u := func(i int) uint32 { return binary.LittleEndian.Uint32(body[i*4:]) }
	switch {
	case obj == cs.copyMgr.id && op == 0 && cs.copyMgr.id != 0: // create_session(new_id, source, options)
		id := u(0)
		cs.srv.write(frame(id, 0, appendU32(appendU32(nil, cs.width), cs.height)))
		for _, f := range cs.formats {
			cs.srv.write(frame(id, 1, appendU32(nil, f)))
		}
		cs.srv.write(frame(id, 4, nil))
	case obj == cs.shm.id && op == 0 && cs.shm.id != 0: // create_pool(new_id, fd, size)
		fd := cs.srv.takeFD()
		size := int(u(1))
		m, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
		_ = unix.Close(fd)
		if err != nil {
			cs.srv.t.Errorf("server mmap: %v", err)
			return
		}
		cs.mu.Lock()
		cs.pools[u(0)] = m
		cs.mu.Unlock()
	case op == 0 && len(body) == 24: // wl_shm_pool.create_buffer(new_id, offset, w, h, stride, format)
		cs.mu.Lock()
		if m, ok := cs.pools[obj]; ok {
			cs.bufs[u(0)] = m[u(1):]
		}
		cs.mu.Unlock()
	case op == 1 && len(body) == 4: // frame.attach_buffer(buffer): remember per frame
		cs.mu.Lock()
		cs.frameBuf[obj] = u(0)
		cs.mu.Unlock()
	case op == 3 && len(body) == 0: // frame.capture
		cs.mu.Lock()
		mem := cs.bufs[cs.frameBuf[obj]]
		cs.captures++
		cs.mu.Unlock()
		for i := range mem[:cs.width*cs.height*4] {
			mem[i] = pattern(i)
		}
		cs.srv.write(frame(obj, 3, nil))
	}
}

type capEnv struct {
	c  *neferclient.Conn
	cs *captureServer
	l  *capture.Lister
	cp *capture.Capturer
	tl capture.Toplevel
}

func newCapEnv(t *testing.T, w, h uint32, formats ...uint32) *capEnv {
	t.Helper()
	c, srv := connectWire(t, []wireGlobal{{listGlobal, listIface, 1}, {srcMgrGlobal, srcMgrIface, 1},
		{copyMgrGlobal, copyMgrIface, 1}, {shmGlobal, shmIface, 1}}, nil)
	cs := installCaptureServer(t, srv, w, h, formats...)
	l, err := capture.NewLister(c)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	list := srv.waitBound(listGlobal)
	cp, err := capture.NewCapturer(c, l, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cp.Close() })
	cs.mu.Lock()
	cs.srcMgr, cs.copyMgr, cs.shm = srv.waitBound(srcMgrGlobal), srv.waitBound(copyMgrGlobal), srv.waitBound(shmGlobal)
	cs.mu.Unlock()
	announce(srv, list, handleOne, "app", "title", "ident")
	tl := awaitToplevels(t, l, 1)[0]
	return &capEnv{c: c, cs: cs, l: l, cp: cp, tl: tl}
}

func TestCaptureHappyPath(t *testing.T) {
	e := newCapEnv(t, 5, 3, fmtXRGB, fmtARGB)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var f capture.Frame
	require.NoError(t, e.cp.Capture(ctx, e.tl, &f))
	require.Equal(t, 5, f.Width)
	require.Equal(t, 3, f.Height)
	require.Equal(t, 20, f.Stride)
	require.Equal(t, uint32(fmtARGB), f.Format, "argb8888 is preferred")
	require.Len(t, f.Pix, 60)
	for i, b := range f.Pix {
		if b != pattern(i) {
			t.Fatalf("pixel byte %d = %d, want %d", i, b, pattern(i))
		}
	}
	eventually(t, func() bool {
		return e.cs.count(e.cs.srcMgr.id, 0) == 1
	}, "create_source")
}

func TestCaptureStaleHandleIsGone(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.srv.write(frame(handleOne, opHClosed, nil))
	eventually(t, func() bool {
		require.NoError(t, e.l.Dispatch())
		return len(e.l.Toplevels()) == 0
	}, "toplevel closed")

	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(context.Background(), e.tl, &f), capture.ErrGone)
	require.ErrorIs(t, e.cp.Capture(context.Background(), capture.Toplevel{ID: 999}, &f), capture.ErrGone)
	require.Zero(t, e.cs.count(e.cs.srcMgr.id, 0), "no create_source may be sent")
	require.Zero(t, e.cs.count(e.cs.copyMgr.id, 0))
}

func TestCaptureUnsupportedFormat(t *testing.T) {
	e := newCapEnv(t, 2, 2, 0x34325241) // only AR24-like fourcc, no argb/xrgb8888
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(context.Background(), e.tl, &f), capture.ErrUnsupported)
	// The source and session are destroyed on this path too.
	eventually(t, func() bool { return e.cs.count(e.cs.srcMgr.id, 0) == 1 }, "create_source")
}

func TestCapturerMissingGlobals(t *testing.T) {
	c, _ := connectWire(t, []wireGlobal{{listGlobal, listIface, 1}}, nil)
	l, err := capture.NewLister(c)
	require.NoError(t, err)
	cp, err := capture.NewCapturer(c, l, nil)
	require.Nil(t, cp)
	require.ErrorIs(t, err, capture.ErrUnsupported)
	var ce *neferclient.CapabilityError
	require.ErrorAs(t, err, &ce)
	require.Equal(t, srcMgrIface, ce.Name)
}

// captureAllocs returns the allocations of one steady-state capture of a
// w x h toplevel into a reused Frame.
func captureAllocs(t *testing.T, w, h uint32) float64 {
	t.Helper()
	e := newCapEnv(t, w, h, fmtARGB)
	var f capture.Frame
	ctx := context.Background()
	for range 2 {
		require.NoError(t, e.cp.Capture(ctx, e.tl, &f))
	}
	return testing.AllocsPerRun(20, func() {
		if err := e.cp.Capture(ctx, e.tl, &f); err != nil {
			t.Fatal(err)
		}
	})
}

// TestAllocCaptureSteady guards the steady state of a second same-size
// capture. The generated bindings allocate one proxy and its handler slice
// for each of the three protocol objects a capture creates (source, session,
// frame) and wlturbo allocates a zombie entry when each is destroyed, so the
// count is not zero. What this guards is that nothing else allocates: the
// shm buffer, the Frame pixels and the handlers are reused, so the count is a
// small constant independent of the image size.
func TestAllocCaptureSteady(t *testing.T) {
	skipUnderRace(t)
	small := captureAllocs(t, 16, 16)
	large := captureAllocs(t, 256, 128)
	t.Logf("allocs per same-size capture: %v (16x16), %v (256x128)", small, large)
	require.LessOrEqual(t, small, 16.0, "protocol objects only")
	require.InDelta(t, small, large, 1, "allocations must not grow with the image size")
}
