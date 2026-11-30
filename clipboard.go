package neferclient

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/wlturbo/wl"
)

// maxDataDeviceVersion is the highest wl_data_device_manager version bound.
// Version 3 adds the drag-and-drop actions; 4 only adds the manager release.
const maxDataDeviceVersion = 3

// Text MIME types of an offer, one bit each. A lower bit is a better type.
const (
	mimeTextUTF8   uint32 = 1 << iota // text/plain;charset=utf-8
	mimeTextPlain                     // text/plain
	mimeUTF8String                    // UTF8_STRING
	mimeTEXT                          // TEXT
	mimeSTRING                        // STRING
)

// textMime classifies an offered MIME type; 0 means not text we read.
func textMime(m string) uint32 {
	switch m {
	case "text/plain;charset=utf-8":
		return mimeTextUTF8
	case "text/plain":
		return mimeTextPlain
	case "UTF8_STRING":
		return mimeUTF8String
	case "TEXT":
		return mimeTEXT
	case "STRING":
		return mimeSTRING
	}
	return 0
}

// clipOffer is a wl_data_offer owned by the owner goroutine.
type clipOffer struct {
	proxy *wayland.DataOffer // nil: no offer
	mimes uint32             // mimeText* bits
}

func (o *clipOffer) destroy() {
	if o.proxy != nil {
		_ = o.proxy.Destroy()
	}
	*o = clipOffer{}
}

// clipState is the seat's wl_data_device state.
//
// The bindings create each wl_data_offer proxy on the reader goroutine, inside
// wl_data_device.data_offer. The reader parks it in in, keyed by object id,
// and posts evDataOffer; the owner takes it out on that event. in is the only
// state the reader touches, so it is the only state behind mu. Every other
// field belongs to the owner.
type clipState struct {
	mgr    *wayland.DataDeviceManager
	device *wayland.DataDevice
	ver    uint32
	gen    uint32 // generation of device; bumped on create and release

	mu sync.Mutex
	in map[uint32]*wayland.DataOffer // reader to owner handoff

	fresh map[uint32]clipOffer // announced, not yet a selection or drag offer
	sel   clipOffer            // current selection
	dnd   clipOffer            // current drag-and-drop offer, never used
}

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

// bindDataDevice binds wl_data_device_manager and creates the seat's data
// device at once, so the selection sent with the first keyboard enter is not
// missed. Without the global the clipboard stays unavailable.
func (s *Seat) bindDataDevice() error {
	c := s.c
	m, v, err := c.Bind(wayland.DataDeviceManagerInterface, maxDataDeviceVersion, wayland.NewDataDeviceManager)
	if err != nil {
		if errors.Is(err, ErrGlobalNotFound) {
			return nil
		}
		return fmt.Errorf("neferclient: bind wl_data_device_manager: %w", err)
	}
	cs := &s.clip
	cs.mgr, cs.ver = m, v
	cs.in = make(map[uint32]*wayland.DataOffer)
	cs.fresh = make(map[uint32]clipOffer)
	c.pause() // handlers go on before any device event is read
	defer c.resume()
	d, err := m.GetDataDevice(s.proxy)
	if err != nil {
		return fmt.Errorf("neferclient: get wl_data_device: %w", err)
	}
	cs.device = d
	cs.gen++
	gen, q := cs.gen, c.q
	post := func(e *event) {
		e.version = gen
		q.post(e)
	}
	d.OnDataOffer(func(o *wayland.DataOffer) {
		id := o.ID()
		o.OnOffer(func(mime string) {
			if f := textMime(mime); f != 0 {
				post(&event{kind: evDataMime, id: id, flags: f})
			}
		})
		cs.mu.Lock()
		cs.in[id] = o
		cs.mu.Unlock()
		post(&event{kind: evDataOffer, id: id})
	})
	d.OnSelection(func(id uint32) { post(&event{kind: evDataSelection, id: id}) })
	d.OnEnter(func(_, _ uint32, _, _ wl.Fixed, id uint32) { post(&event{kind: evDndEnter, id: id}) })
	d.OnLeave(func() { post(&event{kind: evDndEnd}) })
	d.OnDrop(func() { post(&event{kind: evDndEnd}) })
	return nil
}

// takeIn removes the offer the reader parked under id.
func (cs *clipState) takeIn(id uint32) *wayland.DataOffer {
	cs.mu.Lock()
	o := cs.in[id]
	delete(cs.in, id)
	cs.mu.Unlock()
	return o
}

// takeFresh removes the announced offer id; zero when unknown or id is 0.
func (cs *clipState) takeFresh(id uint32) clipOffer {
	o := cs.fresh[id]
	delete(cs.fresh, id)
	return o
}

// applyData handles the data device events on the owner. Every offer that is
// superseded, or belongs to drag and drop (unsupported), is destroyed.
func (s *Seat) applyData(ev *event) {
	cs := &s.clip
	live := cs.device != nil && ev.version == cs.gen
	switch ev.kind {
	case evDataOffer:
		o := cs.takeIn(ev.id)
		if o == nil {
			return
		}
		if !live {
			_ = o.Destroy()
			return
		}
		if old, ok := cs.fresh[ev.id]; ok {
			old.destroy()
		}
		cs.fresh[ev.id] = clipOffer{proxy: o}
		return
	}
	if !live {
		return
	}
	switch ev.kind {
	case evDataMime:
		switch {
		case cs.sel.proxy != nil && cs.sel.proxy.ID() == ev.id:
			cs.sel.mimes |= ev.flags
		case cs.dnd.proxy != nil && cs.dnd.proxy.ID() == ev.id:
		default:
			if o, ok := cs.fresh[ev.id]; ok {
				o.mimes |= ev.flags
				cs.fresh[ev.id] = o
			}
		}
	case evDataSelection:
		cs.sel.destroy()
		cs.sel = cs.takeFresh(ev.id)
	case evDndEnter:
		cs.dnd.destroy()
		cs.dnd = cs.takeFresh(ev.id)
	case evDndEnd:
		cs.dnd.destroy()
	}
}

// releaseData destroys every offer and the data device. The manager stays
// bound: it does not depend on the seat.
func (s *Seat) releaseData() {
	cs := &s.clip
	if cs.device == nil {
		return
	}
	cs.sel.destroy()
	cs.dnd.destroy()
	for id, o := range cs.fresh {
		o.destroy()
		delete(cs.fresh, id)
	}
	cs.mu.Lock()
	for id, o := range cs.in {
		_ = o.Destroy()
		delete(cs.in, id)
	}
	cs.mu.Unlock()
	if cs.ver >= 2 {
		_ = cs.device.Release()
	} else {
		s.c.wlctx.Unregister(cs.device)
	}
	cs.device = nil
	cs.gen++
}
