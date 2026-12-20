package capture

import (
	"context"

	"bnema.dev/go-wayland-bindings/client/extimagecapturesource"
	"bnema.dev/neferclient"
)

// OutputCapturer captures single frames of a whole output into shm memory.
// Every method runs on the connection's owner goroutine.
type OutputCapturer struct {
	src     outputSourceManager
	session copySession
}

// NewOutputCapturer binds the output capture source manager, the copy capture
// manager and wl_shm on c. A missing global yields an error matching
// [ErrUnsupported] and carrying a [neferclient.CapabilityError]. h receives
// notifications for connection events that Capture dispatches; nil discards them.
func NewOutputCapturer(c *neferclient.Conn, h neferclient.Handler) (*OutputCapturer, error) {
	src, _, err := bindRequired(c, extimagecapturesource.ExtOutputImageCaptureSourceManagerInterface, 1,
		extimagecapturesource.NewExtOutputImageCaptureSourceManager)
	if err != nil {
		return nil, err
	}
	cp := &OutputCapturer{src: src}
	if err := cp.session.bind(c, h); err != nil {
		_ = src.Destroy()
		return nil, err
	}
	return cp, nil
}

// Capture copies one frame of the output identified by global (see
// [neferclient.Output.Global]) into dst, growing dst.Pix only when it is too
// small. The capture does not include the cursor. An unknown or not yet
// described output returns [ErrGone] without sending a capture request.
// Capture dispatches up to one batch of pending connection events before
// resolving the output; a removal queued behind a full batch is seen by the
// next call.
// Capture returns [ErrDenied] on refusal, [ErrStopped] when an active session
// stops while the output is still present, [ErrUnsupported] when no usable
// shm format is offered, and ctx.Err() when ctx ends first. Transport and
// binding errors are wrapped with the failing step. The source, session and
// frame objects are destroyed on every path after creation.
func (cp *OutputCapturer) Capture(ctx context.Context, global uint32, dst *Frame) error {
	s := &cp.session
	if s.closed {
		return neferclient.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.c.Dispatch(s.h); err != nil {
		return step("dispatch", err)
	}
	return s.capture(ctx, dst, func() (*extimagecapturesource.ExtImageCaptureSource, error) {
		output := s.c.OutputProxy(global)
		if output == nil {
			return nil, ErrGone
		}
		src, err := cp.src.CreateSource(output)
		return src, step("create source", err)
	}, func(alive error) error {
		// The reader can report a stop before wait consumes the registry wake.
		if err := s.c.Dispatch(s.h); err != nil {
			return step("dispatch", err)
		}
		if s.c.OutputProxy(global) == nil {
			return ErrGone
		}
		return alive
	})
}

// Close destroys the cached buffer and the bound managers. It is idempotent.
// On wl_shm version 1 the object is left to the connection.
func (cp *OutputCapturer) Close() error {
	return cp.session.close(cp.src.Destroy)
}
