package gui

import (
	"context"
	"time"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
)

// The seams below are the parts of neferclient and NeferGUI that Surface
// uses. They exist for tests; production code passes the concrete types.

// wlSurface is the part of *neferclient.Surface that Surface drives.
type wlSurface interface {
	ID() neferclient.SurfaceID
	Size() (w, h int32, scale float64)
	Feedback() *neferclient.Feedback
	ImportBuffer(id uint64, b *neferclient.Buffer) error
	DestroyBuffer(id uint64) error
	ImportTimeline(id uint64, fd int) error
	DestroyTimeline(id uint64) error
	DestroyImports() error
	Present(p *neferclient.Present) error
	SetInputRegion(rects []neferclient.Rect) error
	Close() error
}

// fdWatcher watches release eventfds; *neferclient.Conn implements it.
type fdWatcher interface {
	WatchFD(fd int, id uint64) error
	UnwatchFD(fd int) error
}

// cursorSetter sets the pointer shape; *neferclient.Seat implements it.
type cursorSetter interface {
	SetCursor(shape neferclient.CursorShape) error
}

// clipboardSeat is the clipboard of *neferclient.Seat that Clipboard wraps.
type clipboardSeat interface {
	SetClipboardText(text []byte) error
	ReadClipboardText(ctx context.Context, limit int, deliver func([]byte, error)) error
}

// renderer is the non-generic part of *nefergui.Renderer. Render is generic
// over the model, so Surface holds it separately: a
// newRenderer func(nefergui.RendererConfig) (renderer, func(*nefergui.Output) (bool, error), error)
// field builds both, and a render func(*nefergui.Output) (bool, error) field
// keeps the closure of the last build.
type renderer interface {
	Wake() <-chan struct{}
	Pending() bool
	Deadline() (time.Time, bool)
	Resize(width, height int, scale float64)
	Invalidate()
	Input(ev *nefergui.Input) bool
	Released(buffer uint64) error
	Close() error
}

var (
	_ wlSurface     = (*neferclient.Surface)(nil)
	_ fdWatcher     = (*neferclient.Conn)(nil)
	_ cursorSetter  = (*neferclient.Seat)(nil)
	_ clipboardSeat = (*neferclient.Seat)(nil)
	_ renderer      = (*nefergui.Renderer)(nil)
)
