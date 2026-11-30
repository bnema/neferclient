package gui

import (
	"context"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
)

// Clipboard is the NeferGUI clipboard port over the connection's seat. Set it
// as Config.Renderer.Clipboard. It must be used on the owner goroutine, which
// is where NeferGUI calls it (during Build). Pastes are delivered from
// Conn.Dispatch.
//
// A read stays pending until a later Dispatch, also when its context is
// cancelled. NeferGUI cancels the previous paste before it starts the next,
// so only a burst of more than four pastes between two Dispatch calls fails,
// with neferclient.ErrClipboardBusy, which NeferGUI reports like any other
// paste error.
type Clipboard struct {
	seat clipboardSeat
}

// NewClipboard returns the clipboard of conn's seat.
func NewClipboard(conn *neferclient.Conn) *Clipboard {
	return &Clipboard{seat: conn.Seat()}
}

// WriteText sets the selection to a copy of text; see Seat.SetClipboardText.
func (c *Clipboard) WriteText(text []byte) error { return c.seat.SetClipboardText(text) }

// ReadTextAsync reads the selection; see Seat.ReadClipboardText.
func (c *Clipboard) ReadTextAsync(ctx context.Context, limit int, deliver func([]byte, error)) error {
	return c.seat.ReadClipboardText(ctx, limit, deliver)
}

var _ nefergui.Clipboard = (*Clipboard)(nil)
