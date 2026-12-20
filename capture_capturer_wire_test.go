package neferclient_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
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
	srv                          *wireServer
	srcMgr, copyMgr, shm         boundObject
	width, height                uint32
	formats                      []uint32
	mu                           sync.Mutex
	reqs                         []reqKey
	pools                        map[uint32][]byte // pool id -> mapping
	bufs                         map[uint32][]byte // wl_buffer id -> its memory
	frameBuf                     map[uint32]uint32
	captures                     int
	sourceTarget, sessionOptions uint32

	// Object ids the client created, to recognize their requests.
	sources, sessions, frames []uint32
	frameSession              map[uint32]uint32

	// Optional overrides of the compositor's answers; nil means the default.
	// They run on the wire server goroutine and may write events.
	onSession func(session uint32, n int) // n counts create_session requests
	onCapture func(frame uint32, n int)   // n counts capture requests
	nSessions int
}

func contains(ids []uint32, id uint32) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// destroyed counts the destructor requests the server saw for the objects of
// one kind: source.destroy, session.destroy (op 1) or frame.destroy.
func (cs *captureServer) destroyed(kind string) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	n := 0
	for _, r := range cs.reqs {
		switch {
		case kind == "source" && r.op == 0 && contains(cs.sources, r.obj):
			n++
		case kind == "session" && r.op == 1 && contains(cs.sessions, r.obj):
			n++
		case kind == "frame" && r.op == 0 && contains(cs.frames, r.obj):
			n++
		}
	}
	return n
}

// frameRequests counts requests with opcode op on any frame object.
func (cs *captureServer) frameRequests(op uint16) int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	n := 0
	for _, r := range cs.reqs {
		if r.op == op && contains(cs.frames, r.obj) {
			n++
		}
	}
	return n
}

func (cs *captureServer) setSession(f func(session uint32, n int)) {
	cs.mu.Lock()
	cs.onSession = f
	cs.mu.Unlock()
}

func (cs *captureServer) setCapture(f func(frame uint32, n int)) {
	cs.mu.Lock()
	cs.onCapture = f
	cs.mu.Unlock()
}

// sendConstraints announces the buffer constraints on a session.
func (cs *captureServer) sendConstraints(session uint32) {
	cs.srv.write(frame(session, 0, appendU32(appendU32(nil, cs.width), cs.height)))
	for _, f := range cs.formats {
		cs.srv.write(frame(session, 1, appendU32(nil, f)))
	}
	cs.srv.write(frame(session, 4, nil))
}

// sendPixels writes the pattern into the frame's buffer and answers ready.
func (cs *captureServer) sendPixels(fr uint32) {
	cs.mu.Lock()
	mem := cs.bufs[cs.frameBuf[fr]]
	cs.mu.Unlock()
	for i := range mem[:cs.width*cs.height*4] {
		mem[i] = pattern(i)
	}
	cs.srv.write(frame(fr, 3, nil))
}

func pattern(i int) byte { return byte(i*7 + 3) }

// installCaptureServer sets the hook; call it right after connecting and
// before creating the Capturer so no bind request is missed.
func installCaptureServer(t *testing.T, srv *wireServer, w, h uint32, formats ...uint32) *captureServer {
	t.Helper()
	cs := &captureServer{srv: srv, width: w, height: h, formats: formats,
		pools: map[uint32][]byte{}, bufs: map[uint32][]byte{},
		frameBuf: map[uint32]uint32{}, frameSession: map[uint32]uint32{}}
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
	case obj == cs.srcMgr.id && op == 0 && cs.srcMgr.id != 0: // create_source(new_id, handle)
		cs.mu.Lock()
		cs.sources = append(cs.sources, u(0))
		cs.sourceTarget = u(1)
		cs.mu.Unlock()
	case obj == cs.copyMgr.id && op == 0 && cs.copyMgr.id != 0: // create_session(new_id, source, options)
		id := u(0)
		cs.mu.Lock()
		cs.sessions = append(cs.sessions, id)
		cs.sessionOptions = u(2)
		cs.nSessions++
		fn, n := cs.onSession, cs.nSessions
		cs.mu.Unlock()
		if fn != nil {
			fn(id, n)
		} else {
			cs.sendConstraints(id)
		}
	case op == 0 && len(body) == 4 && contains(cs.sessions, obj): // create_frame(new_id)
		cs.mu.Lock()
		cs.frames = append(cs.frames, u(0))
		cs.frameSession[u(0)] = obj
		cs.mu.Unlock()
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
		cs.captures++
		fn, n := cs.onCapture, cs.captures
		cs.mu.Unlock()
		if fn != nil {
			fn(obj, n)
		} else {
			cs.sendPixels(obj)
		}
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
	// ready was sent after the server handled create_source: no waiting.
	require.Equal(t, 1, e.cs.count(e.cs.srcMgr.id, 0), "create_source")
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
	requireCleanedUp(t, e, 0)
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
// count is not zero (measured: 12). What this guards is that nothing else allocates: the
// shm buffer, the Frame pixels and the handlers are reused, so the count is a
// small constant independent of the image size.
func TestAllocCaptureSteady(t *testing.T) {
	skipUnderRace(t)
	small := captureAllocs(t, 16, 16)
	large := captureAllocs(t, 256, 128)
	t.Logf("allocs per same-size capture: %v (16x16), %v (256x128)", small, large)
	require.LessOrEqual(t, small, 12.0, "measured: protocol objects only")
	require.InDelta(t, small, large, 1, "allocations must not grow with the image size")
}

// capSettle returns once the server has handled every request sent so far: it
// answers requests in order, so a roundtrip is a barrier. No sleeping.
func capSettle(t *testing.T, e *capEnv) {
	t.Helper()
	require.NoError(t, e.c.Roundtrip())
}

// requireCleanedUp waits until the server has seen the destroy requests, then
// checks the exact counts. It polls the server's record instead of using a
// roundtrip: wireServer answers every argument-less destructor with a
// delete_id, which a server-allocated toplevel handle must not receive.
func requireCleanedUp(t *testing.T, e *capEnv, frames int) {
	t.Helper()
	eventually(t, func() bool {
		return e.cs.destroyed("source") >= 1 && e.cs.destroyed("session") >= 1 && e.cs.destroyed("frame") >= frames
	}, "destroy requests")
	require.Equal(t, 1, e.cs.destroyed("source"), "source destroyed")
	require.Equal(t, 1, e.cs.destroyed("session"), "session destroyed")
	require.Equal(t, frames, e.cs.destroyed("frame"), "frames destroyed")
}

func TestCaptureSessionStoppedIsDenied(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setSession(func(session uint32, _ int) { e.cs.srv.write(frame(session, 5, nil)) })
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(context.Background(), e.tl, &f), capture.ErrDenied)
	requireCleanedUp(t, e, 0)
}

func failFrame(e *capEnv, reason uint32) func(uint32, int) {
	return func(fr uint32, _ int) { e.cs.srv.write(frame(fr, 4, appendU32(nil, reason))) }
}

func TestCaptureFailedStoppedAfterClosedIsGone(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setCapture(func(fr uint32, n int) {
		e.cs.srv.write(frame(handleOne, opHClosed, nil)) // queued before the failure
		failFrame(e, 2)(fr, n)
	})
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(context.Background(), e.tl, &f), capture.ErrGone)
	requireCleanedUp(t, e, 1)
}

func TestCaptureFailedStoppedAliveIsStopped(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setCapture(failFrame(e, 2))
	var f capture.Frame
	err := e.cp.Capture(context.Background(), e.tl, &f)
	require.ErrorIs(t, err, capture.ErrStopped)
	require.NotErrorIs(t, err, capture.ErrGone)
	requireCleanedUp(t, e, 1)
}

func TestCaptureFailedUnknownIsDenied(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setCapture(failFrame(e, 0))
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(context.Background(), e.tl, &f), capture.ErrDenied)
	requireCleanedUp(t, e, 1)
}

// capCtx returns a context with a deadline, so that a regression that waits
// for an event which never comes fails fast instead of hanging.
func capCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// failConstraints answers the first capture with a buffer_constraints
// failure, in the order given by order, then the following ones with pixels.
func failConstraints(e *capEnv, order string) {
	var sess uint32
	e.cs.setSession(func(session uint32, _ int) { sess = session; e.cs.sendConstraints(session) })
	e.cs.setCapture(func(fr uint32, n int) {
		if n > 1 {
			e.cs.sendPixels(fr)
			return
		}
		switch order {
		case "constraints-first": // NeferWL's order when the size changed
			e.cs.sendConstraints(sess)
			e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
		case "failed-first":
			e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
			e.cs.sendConstraints(sess)
		case "no-constraints": // NeferWL sends none when the size did not change
			e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
		}
	})
}

func TestCaptureBufferConstraintsRetriesOnce(t *testing.T) {
	for _, order := range []string{"constraints-first", "failed-first", "no-constraints"} {
		t.Run(order, func(t *testing.T) {
			e := newCapEnv(t, 4, 4, fmtARGB)
			failConstraints(e, order)
			var f capture.Frame
			require.NoError(t, e.cp.Capture(capCtx(t), e.tl, &f))
			require.Len(t, f.Pix, 64)
			for i, b := range f.Pix {
				if b != pattern(i) {
					t.Fatalf("pixel byte %d = %d, want %d", i, b, pattern(i))
				}
			}
			requireCleanedUp(t, e, 2)
			require.Equal(t, 2, e.cs.frameRequests(1), "attach_buffer once per frame")
			require.Equal(t, 2, e.cs.frameRequests(3), "capture once per frame")
			require.Equal(t, 1, e.cs.count(e.cs.copyMgr.id, 0), "one session")
		})
	}
}

func TestCaptureBufferConstraintsUseLatestBatch(t *testing.T) {
	e := newCapEnv(t, 4, 4, fmtARGB)
	var sess uint32
	e.cs.setSession(func(session uint32, _ int) { sess = session; e.cs.sendConstraints(session) })
	e.cs.setCapture(func(fr uint32, n int) {
		if n == 1 { // the target grew: new batch first, then the failure
			e.cs.width, e.cs.height = 8, 2
			e.cs.sendConstraints(sess)
			e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
			return
		}
		e.cs.sendPixels(fr)
	})
	var f capture.Frame
	require.NoError(t, e.cp.Capture(capCtx(t), e.tl, &f))
	require.Equal(t, 8, f.Width)
	require.Equal(t, 2, f.Height)
}

func TestCaptureBufferConstraintsTwiceIsDenied(t *testing.T) {
	for _, order := range []string{"constraints-first", "failed-first", "no-constraints"} {
		t.Run(order, func(t *testing.T) {
			e := newCapEnv(t, 4, 4, fmtARGB)
			var sess uint32
			e.cs.setSession(func(session uint32, _ int) { sess = session; e.cs.sendConstraints(session) })
			e.cs.setCapture(func(fr uint32, _ int) {
				switch order {
				case "constraints-first":
					e.cs.sendConstraints(sess)
					e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
				case "failed-first":
					e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
					e.cs.sendConstraints(sess)
				default:
					e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
				}
			})
			var f capture.Frame
			require.ErrorIs(t, e.cp.Capture(capCtx(t), e.tl, &f), capture.ErrDenied)
			requireCleanedUp(t, e, 2)
			require.Equal(t, 2, e.cs.frameRequests(3), "exactly one retry")
		})
	}
}

// cancelOnCapture makes the server cancel ctx when it receives the capture
// request, which is the moment Capture starts waiting for ready.
func cancelOnCapture(e *capEnv, cancel context.CancelFunc) {
	e.cs.setCapture(func(uint32, int) { cancel() })
}

func TestCaptureCancelWhileWaitingForReady(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelOnCapture(e, cancel)

	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(ctx, e.tl, &f), context.Canceled)
	requireCleanedUp(t, e, 1)
}

func TestCaptureNoGoroutineLeak(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	var f capture.Frame
	run := func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancelOnCapture(e, cancel)
		require.ErrorIs(t, e.cp.Capture(ctx, e.tl, &f), context.Canceled)
		cancel()
		e.cs.setCapture(nil)
		require.NoError(t, e.cp.Capture(context.Background(), e.tl, &f))
		capSettle(t, e)
	}
	run() // warm-up: lazily started runtime goroutines
	before := runtime.NumGoroutine()
	for range 10 {
		run()
	}
	require.Equal(t, before, runtime.NumGoroutine())
}

func TestCloseReturnsNil(t *testing.T) {
	for _, shmVersion := range []uint32{1, 2} {
		t.Run(fmt.Sprintf("wl_shm v%d", shmVersion), func(t *testing.T) {
			c, srv := connectWire(t, []wireGlobal{{listGlobal, listIface, 1}, {srcMgrGlobal, srcMgrIface, 1},
				{copyMgrGlobal, copyMgrIface, 1}, {shmGlobal, shmIface, shmVersion}}, nil)
			l, err := capture.NewLister(c)
			require.NoError(t, err)
			cp, err := capture.NewCapturer(c, l, nil)
			require.NoError(t, err)
			// A toplevel announced and left parked: Close destroys its handle.
			announce(srv, srv.waitBound(listGlobal), handleOne, "a", "A", "1")
			eventually(t, func() bool { return l.Pending() > 0 }, "parked toplevel")

			require.NoError(t, cp.Close())
			require.NoError(t, cp.Close(), "idempotent")
			require.NoError(t, l.Close())
			require.NoError(t, l.Close(), "idempotent")
		})
	}
}

func TestCaptureOversizedBufferIsUnsupported(t *testing.T) {
	e := newCapEnv(t, 1<<30, 1, fmtARGB) // a 4 GiB row cannot be described in int32
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(capCtx(t), e.tl, &f), capture.ErrUnsupported)
	requireCleanedUp(t, e, 0)
	require.Zero(t, e.cs.count(e.cs.shm.id, 0), "no pool may be created")

	e2 := newCapEnv(t, 1<<16, 1<<16, fmtARGB) // 16 GiB in total
	require.ErrorIs(t, e2.cp.Capture(capCtx(t), e2.tl, &f), capture.ErrUnsupported)
	require.Zero(t, e2.cs.count(e2.cs.shm.id, 0))
}

func TestNewCapturerDestroysManagersOnBindFailure(t *testing.T) {
	c, srv := connectWire(t, []wireGlobal{{listGlobal, listIface, 1}, {srcMgrGlobal, srcMgrIface, 1},
		{copyMgrGlobal, copyMgrIface, 1}}, nil) // no wl_shm
	cs := installCaptureServer(t, srv, 1, 1, fmtARGB)
	l, err := capture.NewLister(c)
	require.NoError(t, err)
	cp, err := capture.NewCapturer(c, l, nil)
	require.Nil(t, cp)
	require.ErrorIs(t, err, capture.ErrUnsupported)
	src, mgr := srv.waitBound(srcMgrGlobal), srv.waitBound(copyMgrGlobal)
	// destroy is opcode 1 on the source manager and 2 on the copy capture manager.
	eventually(t, func() bool { return cs.count(src.id, 1) == 1 && cs.count(mgr.id, 2) == 1 }, "manager destroy requests")
}

func TestCaptureSessionStoppedAfterClosedIsGone(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setSession(func(session uint32, _ int) {
		e.cs.srv.write(frame(handleOne, opHClosed, nil)) // the toplevel went away: its session stops
		e.cs.srv.write(frame(session, 5, nil))
	})
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(capCtx(t), e.tl, &f), capture.ErrGone)
	requireCleanedUp(t, e, 0)
}

func TestCaptureWrapsTransportErrors(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	require.NoError(t, e.c.Close())
	var f capture.Frame
	err := e.cp.Capture(capCtx(t), e.tl, &f)
	require.Error(t, err)
	require.ErrorContains(t, err, "capture: ")
	require.NotErrorIs(t, err, capture.ErrDenied)
	require.NotNil(t, errors.Unwrap(err), "the cause stays reachable")
}

// A constraints batch that starts right after the first done (NeferWL resends
// them on resize) must not turn the capture into ErrUnsupported.
func TestCaptureSecondBatchAfterDone(t *testing.T) {
	e := newCapEnv(t, 4, 4, fmtARGB)
	e.cs.setSession(func(session uint32, _ int) {
		e.cs.sendConstraints(session)
		e.cs.sendConstraints(session) // a second batch right after the first done
	})
	var f capture.Frame
	require.NoError(t, e.cp.Capture(capCtx(t), e.tl, &f))
	require.Len(t, f.Pix, 64)
}

func TestCaptureSessionStoppedAfterConstraintsIsStopped(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setSession(func(session uint32, _ int) {
		// buffer_size and shm_format, then the stop before any done
		e.cs.srv.write(frame(session, 0, appendU32(appendU32(nil, 2), 2)))
		e.cs.srv.write(frame(session, 1, appendU32(nil, fmtARGB)))
		e.cs.srv.write(frame(session, 5, nil))
	})
	var f capture.Frame
	err := e.cp.Capture(capCtx(t), e.tl, &f)
	require.ErrorIs(t, err, capture.ErrStopped)
	require.NotErrorIs(t, err, capture.ErrGone)
	requireCleanedUp(t, e, 0)
}

func TestCaptureSessionStoppedDuringRetryIsStopped(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	var sess uint32
	e.cs.setSession(func(session uint32, _ int) { sess = session; e.cs.sendConstraints(session) })
	e.cs.setCapture(func(fr uint32, _ int) {
		// buffer_constraints failure with a new batch started by a lone
		// shm_format (no size, no done), then the stop: the retry wait ends
		// on stopped with no constraints.
		e.cs.srv.write(frame(sess, 1, appendU32(nil, fmtARGB)))
		e.cs.srv.write(frame(fr, 4, appendU32(nil, 1)))
		e.cs.srv.write(frame(sess, 5, nil))
	})
	var f capture.Frame
	require.ErrorIs(t, e.cp.Capture(capCtx(t), e.tl, &f), capture.ErrStopped)
	requireCleanedUp(t, e, 1)
}

func TestCaptureSessionStoppedWithoutConstraintsIsDenied(t *testing.T) {
	e := newCapEnv(t, 2, 2, fmtARGB)
	e.cs.setSession(func(session uint32, _ int) { e.cs.srv.write(frame(session, 5, nil)) })
	var f capture.Frame
	err := e.cp.Capture(capCtx(t), e.tl, &f)
	require.ErrorIs(t, err, capture.ErrDenied)
	require.NotErrorIs(t, err, capture.ErrStopped)
}

// Events of the first session that follow its ready (stopped, a new
// constraints batch, done) must not affect the next capture.
func TestCaptureLateEventsOfPreviousSessionIgnored(t *testing.T) {
	e := newCapEnv(t, 3, 3, fmtARGB)
	var sess uint32
	e.cs.setSession(func(session uint32, _ int) { sess = session; e.cs.sendConstraints(session) })
	e.cs.setCapture(func(fr uint32, n int) {
		e.cs.sendPixels(fr)
		if n == 1 {
			e.cs.srv.write(frame(sess, 5, nil))
			e.cs.srv.write(frame(sess, 0, appendU32(appendU32(nil, 9), 9)))
			e.cs.srv.write(frame(sess, 4, nil))
		}
	})
	var f capture.Frame
	for range 3 {
		require.NoError(t, e.cp.Capture(capCtx(t), e.tl, &f))
		require.Len(t, f.Pix, 36)
	}
}
