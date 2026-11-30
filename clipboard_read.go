package neferclient

import (
	"context"
	"errors"
	"fmt"
	"math"

	"golang.org/x/sys/unix"
)

// maxReads bounds concurrent clipboard reads, counting the ones whose outcome
// waits for the next Dispatch. A read beyond it gets ErrClipboardBusy.
const maxReads = 4

// readChunk is the first buffer size of a read; it grows up to limit+1.
const readChunk = 4096

// clipRead is one ReadClipboardText in progress. fd is the pipe's read end
// (always in the epoll set while open), -1 once the outcome is known (done)
// and waits for the next Dispatch.
type clipRead struct {
	live    bool
	fd      int
	tag     uint32
	limit   int
	buf     []byte
	deliver func([]byte, error)
	stop    func() bool // stops the context.AfterFunc
	ctx     context.Context

	done bool // outcome below is final
	data []byte
	err  error
}

// ReadClipboardText starts reading the current clipboard selection as text.
// It returns an error synchronously only when the read cannot start:
// ErrClosed, ErrNoClipboard, ErrClipboardBusy (4 reads already pending), a
// negative limit or a nil deliver.
//
// deliver is called exactly once, later, on the owner goroutine, from
// Dispatch (or from Close): never from within ReadClipboardText. It gets at
// most limit+1 bytes (so the caller can detect oversize data); (nil, nil) when
// there is no selection, it offers no text type, or it is empty; ctx.Err()
// when ctx is done first; ErrClosed when the seat or connection goes away
// while the read is in flight; or a read error. The delivered slice belongs
// to the caller. ReadClipboardText must be called on the owner goroutine.
func (s *Seat) ReadClipboardText(ctx context.Context, limit int, deliver func([]byte, error)) error {
	if s == nil || s.c.closed {
		return ErrClosed
	}
	cs := &s.clip
	switch {
	case cs.device == nil:
		return ErrNoClipboard
	case limit < 0:
		return fmt.Errorf("neferclient: read clipboard: negative limit %d", limit)
	case deliver == nil:
		return errors.New("neferclient: read clipboard: nil deliver")
	}
	r := cs.freeRead()
	if r == nil {
		return ErrClipboardBusy
	}
	tag, _ := cs.next()
	*r = clipRead{live: true, fd: -1, tag: tag, limit: limit, deliver: deliver, ctx: ctx}
	mime := bestMime(cs.sel.mimes)
	switch {
	case ctx.Err() != nil:
		cs.settle(r, nil, ctx.Err())
		return nil
	case cs.sel.proxy == nil || mime == "":
		cs.settle(r, nil, nil)
		return nil
	}
	fd, err := s.c.openReceive(mime, tag)
	if err != nil {
		cs.settle(r, nil, fmt.Errorf("neferclient: read clipboard: %w", err))
		return nil
	}
	r.fd = fd
	q := s.c.q
	r.stop = context.AfterFunc(ctx, func() { q.post(&event{kind: evClipCancel, id: tag}) })
	return nil
}

// openReceive asks the selection offer to write mime into a new pipe and
// returns the read end, non-blocking and armed in epoll with tag. On error
// every descriptor is closed; errors carry the failed step, not the package
// prefix, which ReadClipboardText adds.
func (c *Conn) openReceive(mime string, tag uint32) (int, error) {
	cs := &c.seat.clip
	// Only our end is non-blocking: the flag travels with the descriptor,
	// and a source app doing blocking writes must not see EAGAIN.
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		return -1, fmt.Errorf("pipe: %w", err)
	}
	if err := unix.SetNonblock(p[0], true); err != nil {
		_ = unix.Close(p[0])
		_ = unix.Close(p[1])
		return -1, fmt.Errorf("set non-blocking: %w", err)
	}
	// wlturbo sends the request with sendmsg at once and closes the
	// descriptors itself once it is sent; on error they stay ours.
	if err := cs.sel.proxy.Receive(mime, p[1]); err != nil {
		_ = unix.Close(p[0])
		_ = unix.Close(p[1])
		return -1, fmt.Errorf("receive: %w", err)
	}
	ev := unix.EpollEvent{Events: unix.EPOLLIN | unix.EPOLLONESHOT, Fd: int32(p[0]), Pad: int32(tag)}
	if err := unix.EpollCtl(c.epfd, unix.EPOLL_CTL_ADD, p[0], &ev); err != nil {
		_ = unix.Close(p[0])
		return -1, fmt.Errorf("watch fd %d: %w", p[0], err)
	}
	return p[0], nil
}

// bestMime returns the best text type in mimes, "" for none.
func bestMime(mimes uint32) string {
	for i, m := range textMimes {
		if mimes&(1<<i) != 0 {
			return m
		}
	}
	return ""
}

// freeRead returns a free read slot, nil when all are busy.
func (cs *clipState) freeRead() *clipRead {
	for i := range cs.reads {
		if r := &cs.reads[i]; !r.live {
			return r
		}
	}
	return nil
}

// settle records the outcome of r and closes its pipe; deliver runs at the
// next Dispatch, which the wake signal makes sure happens.
func (cs *clipState) settle(r *clipRead, data []byte, err error) {
	cs.closeRead(r)
	r.done, r.data, r.err, r.buf = true, data, err, nil
	cs.ready = true
	cs.q.signal()
}

// closeRead unregisters and closes the pipe of r and stops its AfterFunc.
func (cs *clipState) closeRead(r *clipRead) {
	if r.stop != nil {
		r.stop()
		r.stop = nil
	}
	if r.fd >= 0 {
		cs.closeFD(r.fd, true)
		r.fd = -1
	}
}

// end frees r and calls its deliver. The slot is free before deliver runs,
// so deliver may start another read.
func (cs *clipState) end(r *clipRead, data []byte, err error) {
	cs.closeRead(r)
	deliver := r.deliver
	*r = clipRead{fd: -1}
	deliver(data, err)
}

// flushReads delivers every settled read, on Dispatch.
func (cs *clipState) flushReads() {
	if !cs.ready {
		return
	}
	cs.ready = false
	for i := range cs.reads {
		if r := &cs.reads[i]; r.live && r.done {
			cs.end(r, r.data, r.err)
		}
	}
}

// cancelRead ends the read tagged tag with its context error. A read that
// already finished matches no tag.
func (cs *clipState) cancelRead(tag uint32) {
	for i := range cs.reads {
		if r := &cs.reads[i]; r.live && !r.done && r.tag == tag {
			cs.end(r, nil, r.ctx.Err())
			return
		}
	}
}

// closeReads ends every read: a settled one with its outcome, one in flight
// with ErrClosed.
func (cs *clipState) closeReads() {
	for i := range cs.reads {
		r := &cs.reads[i]
		switch {
		case !r.live:
		case r.done:
			cs.end(r, r.data, r.err)
		default:
			cs.end(r, nil, ErrClosed)
		}
	}
}

// pull reads what the pipe holds and delivers on EOF, at limit+1 bytes or on
// an error; otherwise it re-arms for EPOLLIN.
func (c *Conn) pull(r *clipRead) {
	cs := &c.seat.clip
	want := r.limit
	if want < math.MaxInt {
		want++
	}
	for {
		if len(r.buf) == cap(r.buf) {
			n := min(want, max(readChunk, 2*cap(r.buf)))
			r.buf = append(make([]byte, 0, n), r.buf...)
		}
		n, err := unix.Read(r.fd, r.buf[len(r.buf):cap(r.buf)])
		switch {
		case err == nil && n == 0: // EOF
			data := r.buf
			if len(data) == 0 {
				data = nil
			}
			cs.end(r, data, nil)
			return
		case err == nil:
			r.buf = r.buf[:len(r.buf)+n]
			if len(r.buf) >= want {
				cs.end(r, r.buf[:want], nil)
				return
			}
		case errors.Is(err, unix.EINTR):
		case errors.Is(err, unix.EAGAIN):
			if err := c.armFDTag(r.fd, unix.EPOLL_CTL_MOD, unix.EPOLLIN, r.tag); err != nil {
				cs.end(r, nil, err)
			}
			return
		default:
			cs.end(r, nil, fmt.Errorf("neferclient: read clipboard: %w", err))
			return
		}
	}
}
