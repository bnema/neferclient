package neferclient

import (
	"context"
	"net"
)

// Test access for the external neferclient_test package, which imports the
// generated mocks (they import this package, so in-package tests cannot).

const RingSize = ringSize

func ConnectConn(ctx context.Context, sock net.Conn) (*Conn, error) { return connectConn(ctx, sock) }

func SocketPath(name string) (string, error) { return socketPath(name) }

func (c *Conn) QueueLen() int { return c.q.length() }

// MarkPresentable stands in for the configure and feedback rounds, which the
// allocation test does not drive over the wire.
func (s *Surface) MarkPresentable(w, h int32) {
	s.width, s.height = w, h
	s.configured, s.frameReady, s.fbDone = true, true, true
}

func (s *Surface) SurfaceObjectID() uint32 { return s.surf.ID() }

// SkipFrameRequests makes Present omit wl_surface.frame.
func (s *Surface) SkipFrameRequests() { s.req = wireRequests{s: s, skipFrame: true} }

// ResetFrame re-arms Present when frame requests are skipped.
func (s *Surface) ResetFrame() { s.frameReady = true }

// UseWireRequests restores the full request path.
func (s *Surface) UseWireRequests() { s.req = wireRequests{s: s} }

// MarkPresented stands in for a committed Present.
func (s *Surface) MarkPresented() { s.presented = true }

// DropFrameCallback marks the pending frame callback as answered.
func (s *Surface) PendingFrame() bool { return !s.frameReady }

// SetSeatErr stands in for a failed wl_seat bind.
func (c *Conn) SetSeatErr(err error) { c.seatErr = err }

// ClipboardState is a snapshot of the seat's data device state.
type ClipboardState struct {
	Device bool   // a wl_data_device exists
	Sel    uint32 // selection offer id, 0 for none
	Mimes  uint32 // text MIME bits of the selection
	Dnd    uint32 // drag offer id, 0 for none
	Fresh  int    // offers announced but not placed yet
	Serial uint32 // latest input serial
}

// ClipboardState returns the data device state.
func (s *Seat) ClipboardState() ClipboardState {
	cs := &s.clip
	st := ClipboardState{Device: cs.device != nil, Mimes: cs.sel.mimes, Fresh: len(cs.fresh), Serial: s.inputSerial}
	if cs.sel.proxy != nil {
		st.Sel = cs.sel.proxy.ID()
	}
	if cs.dnd.proxy != nil {
		st.Dnd = cs.dnd.proxy.ID()
	}
	return st
}

// SeatErr returns the pending seat bind failure.
func (c *Conn) SeatErr() error { return c.seatErr }

// ClipboardTransfers returns the number of clipboard writes in progress.
func (s *Seat) ClipboardTransfers() (n int) {
	for i := range s.clip.xfers {
		if s.clip.xfers[i].live {
			n++
		}
	}
	return n
}
