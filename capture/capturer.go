package capture

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"bnema.dev/go-wayland-bindings/client/extimagecapturesource"
	"bnema.dev/go-wayland-bindings/client/extimagecopycapture"
	"bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/neferclient"
	"bnema.dev/wlturbo/wl"
)

// wl_shm formats a capture can use, in order of preference.
const (
	formatARGB8888 = wayland.FORMAT_ARGB8888
	formatXRGB8888 = wayland.FORMAT_XRGB8888
)

// capState is what the reader goroutine reports to Capture. It belongs to a
// sessState, whose handlers are plain method values created once, so a
// capture allocates no closures. wlturbo can still dispatch an event of the
// previous session just before its owner destroys it: each capture therefore
// uses the other of two sessStates, and events of a state that is not
// Capturer.cur are ignored.
type capState struct {
	// session: the latest constraint batch. A batch is the buffer_size and
	// shm_format events up to the next done; the first event after a done
	// starts a new one and drops the old values.
	gotSize bool
	w, h    uint32
	formats uint8 // bit 0: argb8888, bit 1: xrgb8888
	inBatch bool  // constraint events arrived since the last done
	done    bool  // a batch is complete
	stopped bool

	// frame
	ready  bool
	failed bool
	reason uint32
}

// Capturer captures single frames of foreign toplevels into shm memory. Every
// method runs on the connection's owner goroutine, like the Conn it was
// created on.
type Capturer struct {
	c   *neferclient.Conn
	l   *Lister
	h   neferclient.Handler
	src *extimagecapturesource.ExtForeignToplevelImageCaptureSourceManager
	mgr *extimagecopycapture.ExtImageCopyCaptureManager
	shm *wayland.Shm
	// shmVersion is the negotiated wl_shm version: release needs 2.
	shmVersion uint32
	buf        shmBuffer

	closed bool
	signal chan struct{}

	// mu guards cur and the capState of both sessions.
	mu   sync.Mutex
	cur  *sessState
	sess [2]*sessState
	next int
}

// sessState is the state and the handlers of one capture. Two are
// preallocated and alternate, so a late event of the previous session cannot
// write into the state of the current one. The reader handles events in wire
// order, so a capture that sees one of its own events has passed every late
// event of the capture before it; only a capture aborted before its first
// event leaves a narrow window in which a stale event of capture N can reach
// capture N+2.
type sessState struct {
	cp *Capturer
	st capState

	hBufferSize func(w, h uint32)
	hShmFormat  func(f uint32)
	hDone       func()
	hStopped    func()
	hReady      func()
	hFailed     func(reason uint32)
}

func newSessState(cp *Capturer) *sessState {
	s := &sessState{cp: cp}
	s.hBufferSize, s.hShmFormat, s.hDone = s.onBufferSize, s.onShmFormat, s.onSessionDone
	s.hStopped, s.hReady, s.hFailed = s.onStopped, s.onReady, s.onFailed
	return s
}

// NewCapturer binds the toplevel capture source manager, the copy capture
// manager and wl_shm on c. A missing global yields an error matching both
// [ErrUnsupported] and [neferclient.CapabilityError]. l resolves the toplevels
// to capture. h receives the notifications of the connection events that
// Capture dispatches while it waits; nil discards them.
func NewCapturer(c *neferclient.Conn, l *Lister, h neferclient.Handler) (*Capturer, error) {
	cp := &Capturer{c: c, l: l, h: h, signal: make(chan struct{}, 1)}
	cp.sess = [2]*sessState{newSessState(cp), newSessState(cp)}
	var err error
	if cp.src, _, err = bindRequired(c, extimagecapturesource.ExtForeignToplevelImageCaptureSourceManagerInterface, 1,
		extimagecapturesource.NewExtForeignToplevelImageCaptureSourceManager); err != nil {
		return nil, err
	}
	// A bind that fails leaves the managers bound before it: destroy them.
	if cp.mgr, _, err = bindRequired(c, extimagecopycapture.ExtImageCopyCaptureManagerInterface, 1,
		extimagecopycapture.NewExtImageCopyCaptureManager); err != nil {
		_ = cp.src.Destroy()
		return nil, err
	}
	if cp.shm, cp.shmVersion, err = bindRequired(c, wayland.ShmInterface, 2, wayland.NewShm); err != nil {
		_ = cp.src.Destroy()
		_ = cp.mgr.Destroy()
		return nil, err
	}
	return cp, nil
}

func bindRequired[P wl.Proxy](c *neferclient.Conn, iface string, version uint32, newProxy func(*wl.Context) P) (P, uint32, error) {
	p, v, err := c.Bind(iface, version, newProxy)
	if err != nil {
		var zero P
		if errors.Is(err, neferclient.ErrGlobalNotFound) {
			return zero, 0, unsupported(&neferclient.CapabilityError{Name: iface, Cause: err})
		}
		return zero, 0, err
	}
	return p, v, nil
}

// Close destroys the cached buffer and the bound managers. wl_shm.release
// needs version 2: on a version 1 wl_shm the object is left to the connection.
func (cp *Capturer) Close() error {
	if cp.closed {
		return nil
	}
	cp.closed = true
	err := cp.buf.release()
	ds := []func() error{cp.src.Destroy, cp.mgr.Destroy}
	if cp.shmVersion >= 2 {
		ds = append(ds, cp.shm.Release)
	}
	for _, d := range ds {
		if e := d(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

func (cp *Capturer) notify() {
	select {
	case cp.signal <- struct{}{}:
	default:
	}
}

// update runs f on the state under the lock and wakes the waiter, unless s is
// not the current session: the event is a late one of a previous capture.
func (s *sessState) update(f func(*capState)) {
	s.cp.mu.Lock()
	cur := s.cp.cur == s
	if cur {
		f(&s.st)
	}
	s.cp.mu.Unlock()
	if cur {
		s.cp.notify()
	}
}

// startBatch drops the previous constraints when the first event of a new
// batch arrives.
func (s *capState) startBatch() {
	if !s.inBatch {
		s.inBatch = true
		s.gotSize, s.w, s.h, s.formats = false, 0, 0, 0
	}
}

func (s *sessState) onBufferSize(w, h uint32) {
	s.update(func(s *capState) { s.startBatch(); s.gotSize, s.w, s.h = true, w, h })
}

func (s *sessState) onShmFormat(f uint32) {
	s.update(func(s *capState) {
		s.startBatch()
		if f <= formatXRGB8888 {
			s.formats |= 1 << f
		}
	})
}

func (s *sessState) onSessionDone() { s.update(func(s *capState) { s.inBatch, s.done = false, true }) }
func (s *sessState) onStopped()     { s.update(func(s *capState) { s.stopped = true }) }
func (s *sessState) onReady()       { s.update(func(s *capState) { s.ready = true }) }
func (s *sessState) onFailed(reason uint32) {
	// The constraints stay as stored: NeferWL sends a new batch before this
	// event, and none when the size did not change.
	s.update(func(s *capState) { s.failed, s.reason = true, reason })
}

func sessionDone(s *capState) bool { return (s.done && !s.inBatch) || s.stopped }
func frameDone(s *capState) bool   { return s.ready || s.failed }

// wait blocks until cond holds, dispatching the connection's events and
// checking ctx in between. It returns the state copied under the same lock
// that saw cond true: the reader may start a new batch right after.
func (cp *Capturer) wait(ctx context.Context, cond func(*capState) bool) (capState, error) {
	for {
		cp.mu.Lock()
		ok := cond(&cp.cur.st)
		st := cp.cur.st // taken under the lock that saw cond true
		cp.mu.Unlock()
		if ok {
			return st, nil
		}
		select {
		case <-cp.signal:
		case <-cp.c.Wake():
			if err := cp.c.Dispatch(cp.h); err != nil {
				return capState{}, step("dispatch", err)
			}
		case <-ctx.Done():
			return capState{}, ctx.Err()
		}
	}
}

// Capture copies one frame of t into dst, growing dst.Pix only when it is too
// small. The toplevel is captured without the cursor and without any overlay.
// It returns [ErrGone] for a closed or unknown toplevel without sending a
// request, [ErrDenied] when the compositor refuses, [ErrUnsupported] when no
// usable shm format is offered and ctx.Err() when ctx ends first. Transport
// and binding errors are wrapped with the failing step ("capture: create
// session: ..."): match the sentinels with errors.Is. The source, session
// and frame objects are destroyed on every path.
//
// Capture calls [Lister.Dispatch], which replaces the slice [Lister.Toplevels]
// returned earlier: copy what you need from that slice (the Toplevel value t
// is a copy) before calling Capture and do not read the old slice afterwards.
func (cp *Capturer) Capture(ctx context.Context, t Toplevel, dst *Frame) (err error) {
	if cp.closed {
		return neferclient.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cp.l.Dispatch(); err != nil {
		return step("apply toplevel events", err)
	}
	handle, ok := cp.l.handle(t.ID)
	if !ok {
		return ErrGone
	}
	src, err := cp.src.CreateSource(handle)
	if err != nil {
		return step("create source", err)
	}
	defer func() { err = firstErr(err, step("destroy source", src.Destroy())) }()

	cp.mu.Lock()
	cp.next ^= 1
	ss := cp.sess[cp.next]
	ss.st = capState{}
	cp.cur = ss
	cp.mu.Unlock()
	sess := extimagecopycapture.NewExtImageCopyCaptureSession(cp.c.Context())
	sess.OnBufferSize(ss.hBufferSize)
	sess.OnShmFormat(ss.hShmFormat)
	sess.OnDone(ss.hDone)
	sess.OnStopped(ss.hStopped)
	// Options 0: no cursor. The handlers are in place before the request, as
	// the compositor's first events can arrive right after it.
	if err := cp.c.Context().RequestArgs(wl.Request{Proxy: cp.mgr, Opcode: 0,
		Name: "ext_image_copy_capture_manager_v1.create_session", Child: sess},
		wl.ArgObject(sess), wl.ArgObject(src), wl.ArgUint(0)); err != nil {
		return step("create session", err)
	}
	defer func() { err = firstErr(err, step("destroy session", sess.Destroy())) }()

	// A buffer_constraints failure means the buffer did not match what the
	// compositor now expects. It sends the new constraints before the failure,
	// or none when the size is unchanged, so the retry does not wait for a new
	// done: it uses the latest stored batch (and only waits for one that is
	// still arriving). One retry, then give up.
	for attempt := 0; ; attempt++ {
		st, err := cp.wait(ctx, sessionDone)
		if err != nil {
			return err
		}
		if st.stopped || !st.gotSize {
			// The compositor stops a session of a toplevel that went away as
			// well as one it refuses: tell them apart by the toplevel's
			// liveness. A stop before any constraints is a refusal; after
			// constraints, or during the retry, the session was alive.
			alive := ErrDenied
			if st.gotSize || attempt > 0 {
				alive = ErrStopped
			}
			return cp.stoppedErr(t, alive)
		}
		var format uint32
		switch {
		case st.formats&(1<<formatARGB8888) != 0:
			format = formatARGB8888
		case st.formats&(1<<formatXRGB8888) != 0:
			format = formatXRGB8888
		default:
			return ErrUnsupported
		}
		if err := cp.buf.ensure(cp.shm, int(st.w), int(st.h), format); err != nil {
			return step("allocate buffer", err)
		}
		retry, err := cp.captureFrame(ctx, t, sess, dst)
		if !retry || attempt == 1 {
			if retry {
				err = ErrDenied
			}
			return err
		}
	}
}

// captureFrame runs create_frame to ready or failed and copies the pixels.
// retry reports a buffer_constraints failure.
func (cp *Capturer) captureFrame(ctx context.Context, t Toplevel, sess *extimagecopycapture.ExtImageCopyCaptureSession, dst *Frame) (retry bool, err error) {
	cp.mu.Lock()
	ss := cp.cur
	ss.st.ready, ss.st.failed = false, false
	cp.mu.Unlock()
	fr := extimagecopycapture.NewExtImageCopyCaptureFrame(cp.c.Context())
	fr.OnReady(ss.hReady)
	fr.OnFailed(ss.hFailed)
	if err := cp.c.Context().RequestArgs(wl.Request{Proxy: sess, Opcode: 0,
		Name: "ext_image_copy_capture_session_v1.create_frame", Child: fr}, wl.ArgObject(fr)); err != nil {
		return false, step("create frame", err)
	}
	defer func() { err = firstErr(err, step("destroy frame", fr.Destroy())) }()

	if err := fr.AttachBuffer(cp.buf.buf); err != nil {
		return false, step("attach buffer", err)
	}
	if err := fr.DamageBuffer(0, 0, int32(cp.buf.width), int32(cp.buf.height)); err != nil {
		return false, step("damage buffer", err)
	}
	if err := fr.Capture(); err != nil {
		return false, step("capture", err)
	}
	st, err := cp.wait(ctx, frameDone)
	if err != nil {
		return false, err
	}
	failed, reason := st.failed, st.reason
	if !failed {
		dst.Resize(cp.buf.width, cp.buf.height, cp.buf.stride(), cp.buf.format)
		copy(dst.Pix, cp.buf.data)
		return false, nil
	}
	switch reason {
	case extimagecopycapture.FAILURE_REASON_BUFFER_CONSTRAINTS:
		return true, nil
	case extimagecopycapture.FAILURE_REASON_STOPPED:
		return false, cp.stoppedErr(t, ErrStopped)
	default:
		return false, ErrDenied
	}
}

// stoppedErr applies the toplevel events received so far and returns ErrGone
// when t is closed, else alive. A failure of that dispatch is returned
// wrapped.
func (cp *Capturer) stoppedErr(t Toplevel, alive error) error {
	if err := cp.l.Dispatch(); err != nil {
		return step("apply toplevel events", err)
	}
	if _, live := cp.l.handle(t.ID); !live {
		return ErrGone
	}
	return alive
}

// step adds the failing step to a transport or binding error. The cause stays
// reachable with errors.Is and errors.As.
func step(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("capture: %s: %w", what, err)
}

func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
