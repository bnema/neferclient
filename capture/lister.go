package capture

import (
	"errors"
	"sync"

	"bnema.dev/go-wayland-bindings/client/extforeigntoplevellist"
	"bnema.dev/neferclient"
	"bnema.dev/wlturbo/wl"
)

type opKind uint8

const (
	opNew opKind = iota + 1
	opTitle
	opAppID
	opIdentifier
	opDone
	opClosed
)

// op is one protocol event parked by the reader goroutine until Dispatch.
type op struct {
	kind opKind
	seq  uint32
	s    string
	h    *extforeigntoplevellist.ExtForeignToplevelHandle
}

// entry is one known toplevel. Owner goroutine only.
type entry struct {
	seq     uint32
	handle  *extforeigntoplevellist.ExtForeignToplevelHandle
	pending Toplevel // double-buffered: published at done
	live    bool     // a done event published it
}

// Lister tracks the foreign toplevels the compositor announces. The generated
// handlers run on the connection's reader goroutine and only park events;
// [Lister.Dispatch] applies them on the owner goroutine.
type Lister struct {
	list    toplevelList
	changed chan struct{}

	mu      sync.Mutex
	nextSeq uint32
	parked  []op
	stopped bool // Close ran: park drops events

	// Owner goroutine only.
	work    []op
	entries []entry
	view    []Toplevel
	closed  bool
}

// NewLister binds ext_foreign_toplevel_list_v1 on c. A missing global yields
// an error matching both [ErrUnsupported] and [neferclient.CapabilityError].
func NewLister(c *neferclient.Conn) (*Lister, error) {
	l := newLister(nil)
	list, _, err := c.Bind(extforeigntoplevellist.ExtForeignToplevelListInterface, 1,
		func(ctx *wl.Context) *extforeigntoplevellist.ExtForeignToplevelList {
			list := extforeigntoplevellist.NewExtForeignToplevelList(ctx)
			list.OnToplevel(l.onToplevel)
			return list
		})
	if err != nil {
		if errors.Is(err, neferclient.ErrGlobalNotFound) {
			return nil, unsupported(&neferclient.CapabilityError{
				Name: extforeigntoplevellist.ExtForeignToplevelListInterface, Cause: err})
		}
		return nil, err
	}
	l.list = list
	return l, nil
}

func newLister(list toplevelList) *Lister {
	return &Lister{list: list, changed: make(chan struct{}, 1)}
}

// Changed returns a channel with capacity 1 that is signaled when events wait
// for [Lister.Dispatch]. A signal can be stale.
func (l *Lister) Changed() <-chan struct{} { return l.changed }

// Toplevels returns the toplevels that announced themselves completely, in
// announcement order. The slice is owned by the Lister: it is valid until the
// next [Lister.Dispatch] and must not be modified. [Capturer.Capture] calls
// Dispatch, so copy the Toplevel values you keep before capturing.
func (l *Lister) Toplevels() []Toplevel { return l.view }

// Pending returns the number of parked events waiting for [Lister.Dispatch].
func (l *Lister) Pending() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.parked)
}

func (l *Lister) onToplevel(h *extforeigntoplevellist.ExtForeignToplevelHandle) {
	l.mu.Lock()
	l.nextSeq++
	seq := l.nextSeq
	l.mu.Unlock()
	h.OnTitle(func(s string) { l.park(op{kind: opTitle, seq: seq, s: s}) })
	h.OnAppId(func(s string) { l.park(op{kind: opAppID, seq: seq, s: s}) })
	h.OnIdentifier(func(s string) { l.park(op{kind: opIdentifier, seq: seq, s: s}) })
	h.OnDone(func() { l.park(op{kind: opDone, seq: seq}) })
	h.OnClosed(func() { l.park(op{kind: opClosed, seq: seq}) })
	l.park(op{kind: opNew, seq: seq, h: h})
}

func (l *Lister) park(o op) {
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return
	}
	l.parked = append(l.parked, o)
	l.mu.Unlock()
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

// Dispatch applies the parked events on the calling goroutine, which must be
// the connection's owner. It returns the first error of the requests it sent
// (the destroy of a closed handle).
func (l *Lister) Dispatch() error {
	l.mu.Lock()
	l.work, l.parked = l.parked, l.work[:0]
	l.mu.Unlock()
	if len(l.work) == 0 {
		return nil
	}
	var err error
	publish := false
	for i := range l.work {
		o := &l.work[i]
		if l.closed {
			break
		}
		if o.kind == opNew {
			l.entries = append(l.entries, entry{seq: o.seq, handle: o.h})
			continue
		}
		idx := l.find(o.seq)
		if idx < 0 {
			continue
		}
		e := &l.entries[idx]
		switch o.kind {
		case opTitle:
			e.pending.Title = o.s
		case opAppID:
			e.pending.AppID = o.s
		case opIdentifier:
			e.pending.Identifier = o.s
		case opDone:
			e.pending.ID = e.seq
			e.live = true
			publish = true
		case opClosed:
			if e.handle != nil {
				if derr := e.handle.Destroy(); derr != nil && err == nil {
					err = derr
				}
			}
			publish = publish || e.live
			l.entries = append(l.entries[:idx], l.entries[idx+1:]...)
		}
	}
	clear(l.work) // drop the strings and handles
	l.work = l.work[:0]
	if publish {
		l.view = l.view[:0]
		for i := range l.entries {
			if l.entries[i].live {
				l.view = append(l.view, l.entries[i].pending)
			}
		}
	}
	return err
}

func (l *Lister) find(seq uint32) int {
	for i := range l.entries {
		if l.entries[i].seq == seq {
			return i
		}
	}
	return -1
}

// Close stops the list and destroys it, the known handles and the handles
// announced but not yet applied by Dispatch. It does not wait for the
// compositor's finished event: a toplevel announced after Close is dropped
// and its handle is released with the connection. Owner goroutine only;
// further Dispatch calls do nothing.
func (l *Lister) Close() error {
	if l.closed {
		return nil
	}
	l.closed = true
	l.mu.Lock()
	l.stopped = true
	parked := l.parked
	l.parked = nil
	l.mu.Unlock()
	var err error
	for i := range parked {
		if parked[i].kind == opNew && parked[i].h != nil {
			if e := parked[i].h.Destroy(); e != nil && err == nil {
				err = e
			}
		}
	}
	for i := range l.entries {
		if h := l.entries[i].handle; h != nil {
			if e := h.Destroy(); e != nil && err == nil {
				err = e
			}
		}
	}
	l.entries, l.view = l.entries[:0], l.view[:0]
	if l.list != nil {
		if e := l.list.Stop(); e != nil && err == nil {
			err = e
		}
		if e := l.list.Destroy(); e != nil && err == nil {
			err = e
		}
	}
	return err
}

// handle returns the live proxy of the toplevel with the given ID. Owner
// goroutine only; it reflects the events applied by the last Dispatch.
func (l *Lister) handle(id uint32) (*extforeigntoplevellist.ExtForeignToplevelHandle, bool) {
	i := l.find(id)
	if i < 0 || !l.entries[i].live {
		return nil, false
	}
	return l.entries[i].handle, true
}
