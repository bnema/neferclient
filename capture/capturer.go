package capture

import (
	"context"

	"bnema.dev/go-wayland-bindings/client/extimagecapturesource"
	"bnema.dev/neferclient"
)

// Capturer captures single frames of foreign toplevels into shm memory. Every
// method runs on the connection's owner goroutine, like the Conn it was
// created on.
type Capturer struct {
	l       *Lister
	src     *extimagecapturesource.ExtForeignToplevelImageCaptureSourceManager
	session copySession
}

// NewCapturer binds the toplevel capture source manager, the copy capture
// manager and wl_shm on c. A missing global yields an error matching both
// [ErrUnsupported] and [neferclient.CapabilityError]. l resolves the toplevels
// to capture. h receives the notifications of the connection events that
// Capture dispatches while it waits; nil discards them.
func NewCapturer(c *neferclient.Conn, l *Lister, h neferclient.Handler) (*Capturer, error) {
	cp := &Capturer{l: l}
	var err error
	if cp.src, _, err = bindRequired(c, extimagecapturesource.ExtForeignToplevelImageCaptureSourceManagerInterface, 1,
		extimagecapturesource.NewExtForeignToplevelImageCaptureSourceManager); err != nil {
		return nil, err
	}
	if err := cp.session.bind(c, h); err != nil {
		_ = cp.src.Destroy()
		return nil, err
	}
	return cp, nil
}

// Close destroys the cached buffer and the bound managers. wl_shm.release
// needs version 2: on a version 1 wl_shm the object is left to the connection.
func (cp *Capturer) Close() error {
	return cp.session.close(cp.src.Destroy)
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
func (cp *Capturer) Capture(ctx context.Context, t Toplevel, dst *Frame) error {
	if cp.session.closed {
		return neferclient.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := cp.l.Dispatch(); err != nil {
		return step("apply toplevel events", err)
	}
	return cp.session.capture(ctx, dst, func() (*extimagecapturesource.ExtImageCaptureSource, error) {
		handle, ok := cp.l.handle(t.ID)
		if !ok {
			return nil, ErrGone
		}
		src, err := cp.src.CreateSource(handle)
		return src, step("create source", err)
	}, func(alive error) error { return cp.stoppedErr(t, alive) })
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
