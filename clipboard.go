package neferclient

import (
	"bytes"
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/unix"

	"bnema.dev/go-wayland-bindings/client/wayland"
	"bnema.dev/wlturbo/wl"
)

// maxDataDeviceVersion is the highest wl_data_device_manager version bound.
// Version 3 adds the drag-and-drop actions; 4 only adds the manager release.
const maxDataDeviceVersion = 3

// textMimes are the text types, best first. Our source offers all of them
// with the same UTF-8 bytes; an offer's types are a bit set where bit i
// stands for textMimes[i].
var textMimes = [...]string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "TEXT", "STRING"}

// textMime returns the bit of an offered MIME type; 0 means not text we read.
func textMime(m string) uint32 {
	for i, t := range textMimes {
		if m == t {
			return 1 << i
		}
	}
	return 0
}

// clipOffer is a wl_data_offer owned by the owner goroutine.
type clipOffer struct {
	proxy *wayland.DataOffer // nil: no offer
	mimes uint32             // textMimes bits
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

	src    *wayland.DataSource // our current selection source, nil if none
	srcGen uint32              // generation of src; bumped on every new source
	text   []byte              // immutable copy offered by src; transfers share it
	xfers  [maxTransfers]transfer
	reads  [maxReads]clipRead
	ready  bool   // a read holds an outcome for the next Dispatch
	tag    uint32 // last epoll tag of a transfer or read; never 0
	seq    uint64 // transfer start order, to evict the oldest
	epfd   int    // the connection's epoll set, for unregistering transfer and read pipes; -1 after Close
	q      *queue // wakes Dispatch for settled reads
}

// maxTransfers bounds concurrent clipboard writes: a peer that never reads
// cannot hold descriptors forever, the oldest is closed for a new one.
const maxTransfers = 8

// transfer writes data to a receiver's pipe without blocking. A slot with
// live false is free.
type transfer struct {
	live  bool
	fd    int
	tag   uint32 // epoll tag of fd, matched against evFDReady.id
	armed bool   // fd is in the epoll set
	data  []byte
	off   int
	seq   uint64
}

// Clipboard errors.
var (
	// ErrNoClipboard reports that the compositor offers no
	// wl_data_device_manager global or that the connection has no seat.
	ErrNoClipboard = errors.New("neferclient: clipboard unavailable")
	// ErrNoInputSerial reports a copy before any key press or pointer button
	// on this connection's surfaces.
	ErrNoInputSerial = errors.New("neferclient: no input serial for the clipboard yet")
	// ErrClipboardBusy reports that 4 clipboard reads are already pending.
	ErrClipboardBusy = errors.New("neferclient: too many clipboard reads")
)

// SetClipboardText copies text (the caller may reuse its slice) and offers it
// as the clipboard selection with the MIME types text/plain;charset=utf-8,
// text/plain, UTF8_STRING, TEXT and STRING. It uses the serial of the latest
// key press or pointer button on this connection's surfaces and replaces any
// previous offer from this connection. It returns ErrClosed, ErrNoClipboard,
// ErrNoInputSerial or a protocol error. It must be called on the owner
// goroutine. The data device is bound with the seat, so the current selection
// is known before the first copy or paste.
func (s *Seat) SetClipboardText(text []byte) error {
	if s == nil || s.c.closed {
		return ErrClosed
	}
	cs := &s.clip
	if cs.device == nil {
		return ErrNoClipboard
	}
	if s.inputSerial == 0 {
		return ErrNoInputSerial
	}
	src, err := cs.mgr.CreateDataSource()
	if err != nil {
		return fmt.Errorf("neferclient: create wl_data_source: %w", err)
	}
	for _, m := range textMimes {
		if err := src.Offer(m); err != nil {
			_ = src.Destroy()
			return fmt.Errorf("neferclient: offer %s: %w", m, err)
		}
	}
	gen, q := cs.srcGen+1, s.c.q
	src.OnSend(func(_ string, fd *wl.OwnedFD) {
		n, err := fd.Take()
		if err != nil {
			return
		}
		q.post(&event{kind: evSourceSend, version: gen, fd: int32(n)})
	})
	src.OnCancelled(func() { q.post(&event{kind: evSourceCancelled, version: gen}) })
	if err := cs.device.SetSelection(src, s.inputSerial); err != nil {
		_ = src.Destroy()
		return fmt.Errorf("neferclient: set selection: %w", err)
	}
	if cs.src != nil {
		_ = cs.src.Destroy()
	}
	cs.src, cs.srcGen, cs.text = src, gen, bytes.Clone(text)
	return nil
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
	cs.epfd, cs.q = c.epfd, c.q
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
// bound: it does not depend on the seat. The device is detached first, so a
// deliver that runs during the cleanup and copies or pastes again gets
// ErrNoClipboard.
func (s *Seat) releaseData() {
	cs := &s.clip
	d := cs.device
	if d == nil {
		return
	}
	cs.device = nil
	cs.gen++
	cs.sel.destroy()
	cs.dnd.destroy()
	cs.dropSource()
	cs.closeTransfers()
	cs.closeReads()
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
		_ = d.Release()
	} else {
		_ = s.c.wlctx.Abandon(d) // no destructor: a zombie drops late events
	}
}

func (cs *clipState) dropSource() {
	if cs.src != nil {
		_ = cs.src.Destroy()
	}
	cs.src, cs.text = nil, nil
	cs.srcGen++
}

// applySource handles our data source events on the owner.
func (s *Seat) applySource(ev *event, h Handler) {
	cs := &s.clip
	live := cs.src != nil && ev.version == cs.srcGen
	switch ev.kind {
	case evSourceSend:
		fd := int(ev.fd)
		ev.fd = -1 // owned from here on
		if !live {
			_ = unix.Close(fd)
			return
		}
		s.c.startTransfer(fd, cs.text, h)
	case evSourceCancelled:
		if live {
			cs.dropSource()
		}
	}
}

// startTransfer writes data to fd, finishing later through epoll if the pipe
// is full.
func (c *Conn) startTransfer(fd int, data []byte, h Handler) {
	cs := &c.seat.clip
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		h.Error(fmt.Errorf("neferclient: clipboard transfer: %w", err))
		return
	}
	slot := &cs.xfers[0]
	for i := range cs.xfers {
		t := &cs.xfers[i]
		if !t.live {
			slot = t
			break
		}
		if t.seq < slot.seq {
			slot = t
		}
	}
	cs.finish(slot) // no-op on a free slot; else the oldest is evicted
	tag, seq := cs.next()
	*slot = transfer{live: true, fd: fd, tag: tag, data: data, seq: seq}
	c.pump(slot, h)
}

// clipReady continues the transfer (writable) or read (readable) whose pipe
// epoll reported. A stale event (its pipe is gone) matches no tag and is
// ignored.
func (c *Conn) clipReady(ev *event, h Handler) {
	if c.seat == nil {
		return
	}
	cs := &c.seat.clip
	for i := range cs.xfers {
		if t := &cs.xfers[i]; t.live && t.tag == ev.id && int32(t.fd) == ev.fd {
			c.pump(t, h)
			return
		}
	}
	for i := range cs.reads {
		if r := &cs.reads[i]; r.live && r.fd >= 0 && r.tag == ev.id && int32(r.fd) == ev.fd {
			c.pull(r)
			return
		}
	}
}

// next returns a fresh nonzero epoll tag and start sequence.
func (cs *clipState) next() (tag uint32, seq uint64) {
	cs.tag++
	if cs.tag == 0 {
		cs.tag = 1
	}
	cs.seq++
	return cs.tag, cs.seq
}

// pump writes as much as the pipe takes, then re-arms for EPOLLOUT or
// finishes. EPIPE (the receiver went away) is not an error for the caller.
func (c *Conn) pump(t *transfer, h Handler) {
	cs := &c.seat.clip
	for t.off < len(t.data) {
		n, err := unix.Write(t.fd, t.data[t.off:])
		switch {
		case err == nil:
			t.off += n
			continue
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.EAGAIN):
			op := unix.EPOLL_CTL_ADD
			if t.armed {
				op = unix.EPOLL_CTL_MOD
			}
			if err := c.armFDTag(t.fd, op, unix.EPOLLOUT, t.tag); err != nil {
				cs.finish(t)
				h.Error(fmt.Errorf("neferclient: clipboard transfer: %w", err))
				return
			}
			t.armed = true
			return
		case errors.Is(err, unix.EPIPE):
		default:
			h.Error(fmt.Errorf("neferclient: clipboard transfer: %w", err))
		}
		break
	}
	cs.finish(t)
}

// finish unregisters and closes a transfer and frees its slot. The fd leaves
// the epoll set before it is closed, so its number cannot be misrouted once
// reused.
func (cs *clipState) finish(t *transfer) {
	if !t.live {
		return
	}
	cs.closeFD(t.fd, t.armed)
	*t = transfer{}
}

// closeFD closes a transfer or read pipe. An armed fd leaves the epoll set
// first, so its number cannot be misrouted once reused; after Close the
// epoll set is gone and the fd is just closed.
func (cs *clipState) closeFD(fd int, armed bool) {
	if armed && cs.epfd >= 0 {
		_ = unix.EpollCtl(cs.epfd, unix.EPOLL_CTL_DEL, fd, nil)
	}
	_ = unix.Close(fd)
}

// closeTransfers closes every transfer.
func (cs *clipState) closeTransfers() {
	for i := range cs.xfers {
		cs.finish(&cs.xfers[i])
	}
}
