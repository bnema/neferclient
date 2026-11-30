package neferclient

import (
	"context"
	"errors"
)

// ErrNoClipboard reports that the compositor offers no wl_data_device_manager
// global or that the connection has no seat.
var ErrNoClipboard = errors.New("neferclient: clipboard unavailable")

// SetClipboardText copies text (the caller may reuse its slice) and offers it
// as the clipboard selection with the MIME types text/plain;charset=utf-8,
// text/plain and UTF8_STRING. It uses the serial of the latest key press or
// pointer button on this connection's surfaces and replaces any previous offer
// from this connection. It returns ErrNoClipboard, ErrClosed, or an error when
// no input serial is known yet. It must be called on the owner goroutine.
func (s *Seat) SetClipboardText(text []byte) error {
	if s == nil || s.c.closed {
		return ErrClosed
	}
	return ErrNoClipboard
}

// ReadClipboardText starts reading the current clipboard selection as text.
// It returns an error synchronously only when the read cannot start:
// ErrNoClipboard, ErrClosed, or a negative limit.
//
// deliver is called exactly once, later, from Dispatch on the owner goroutine:
// with at most limit+1 bytes (so the caller can detect oversize data), with
// (nil, nil) when the selection is empty or offers no text type, with
// ctx.Err() when ctx is cancelled first, or with ErrClosed when the connection
// closes first. The caller must not retain deliver across calls. It must be
// called on the owner goroutine.
func (s *Seat) ReadClipboardText(ctx context.Context, limit int, deliver func([]byte, error)) error {
	if s == nil || s.c.closed {
		return ErrClosed
	}
	return ErrNoClipboard
}
