package capture

import (
	"errors"

	"bnema.dev/neferclient"
)

var (
	// ErrUnsupported reports a missing protocol global or a buffer format the
	// compositor offers and this package cannot use. A missing global also
	// unwraps to a [neferclient.CapabilityError].
	ErrUnsupported = errors.New("capture: unsupported")
	// ErrDenied reports a refused session or a frame that failed for an
	// unknown reason while the source was still valid.
	ErrDenied = errors.New("capture: denied")
	// ErrGone reports a closed or unknown toplevel, or an unavailable output.
	ErrGone = errors.New("capture: toplevel gone")
	// ErrStopped reports a capture session the compositor stopped.
	ErrStopped = errors.New("capture: session stopped")
)

// unsupportedError is ErrUnsupported carrying the capability error that
// caused it.
type unsupportedError struct {
	cause *neferclient.CapabilityError
}

func (e *unsupportedError) Error() string { return ErrUnsupported.Error() + ": " + e.cause.Error() }

// Unwrap exposes the capability error to errors.As.
func (e *unsupportedError) Unwrap() error { return e.cause }

// Is makes errors.Is(err, ErrUnsupported) true.
func (e *unsupportedError) Is(target error) bool { return target == ErrUnsupported }

// unsupported wraps a capability error so that it matches both
// [ErrUnsupported] and [neferclient.CapabilityError].
func unsupported(cause *neferclient.CapabilityError) error {
	return &unsupportedError{cause: cause}
}

// Toplevel describes one foreign toplevel. ID is the handle the Lister
// assigns; it goes stale once the toplevel closes.
type Toplevel struct {
	ID         uint32
	Identifier string
	AppID      string
	Title      string
}

// Frame is a caller-owned captured image. Reuse one Frame across captures:
// [Frame.Resize] keeps the pixel storage when it is large enough.
type Frame struct {
	Width, Height int
	// Stride is the byte length of one row.
	Stride int
	// Format is a wl_shm format code (argb8888 or xrgb8888).
	Format uint32
	// Pix holds Stride*Height bytes.
	Pix []byte
}

// Resize sets the geometry and format and makes len(Pix) equal Stride*Height.
// It allocates only when the capacity is too small.
func (f *Frame) Resize(width, height, stride int, format uint32) {
	n := stride * height
	if n < 0 {
		n = 0
	}
	if cap(f.Pix) < n {
		f.Pix = make([]byte, n)
	} else {
		f.Pix = f.Pix[:n]
	}
	f.Width, f.Height, f.Stride, f.Format = width, height, stride, format
}
