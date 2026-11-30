package neferclient_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"bnema.dev/neferclient"
	neferclientmocks "bnema.dev/neferclient/mocks"
)

// pasteResult records the deliveries of one ReadClipboardText.
type pasteResult struct {
	n    int
	data []byte
	err  error
}

func (r *pasteResult) deliver(b []byte, err error) {
	r.n++
	r.data, r.err = bytes.Clone(b), err
}

// selectOffer makes id, with mimes, the selection and waits until the seat
// holds it.
func (p *dataPeer) selectOffer(c *neferclient.Conn, id uint32, mimes ...string) {
	p.t.Helper()
	p.offer(id, mimes...)
	p.selection(id)
	require.NoError(p.t, c.Roundtrip())
	dispatchUntil(p.t, c, neferclient.NopHandler{}, func() bool {
		_, sel, _, _, _, _ := c.Seat().ClipboardState()
		return sel == id
	})
}

// received waits for wl_data_offer.receive on offer and returns the mime and
// the write end.
func (p *dataPeer) received(c *neferclient.Conn, offer uint32) (string, int) {
	p.t.Helper()
	require.NoError(p.t, c.Roundtrip())
	reqs := p.requests(offer, 1)
	require.Len(p.t, reqs, 1)
	n := binary.LittleEndian.Uint32(reqs[0])
	return string(reqs[0][4 : 4+n-1]), p.srv.takeFD()
}

func requireWoken(t *testing.T, c *neferclient.Conn) {
	t.Helper()
	select {
	case <-c.Wake():
	default:
		t.Fatal("Dispatch was not woken")
	}
}

func TestClipboardReadNoSelection(t *testing.T) {
	c, _, _, _ := clipSetup(t)
	for len(c.Wake()) > 0 {
		<-c.Wake()
	}
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 10, r.deliver))
	require.Zero(t, r.n, "never delivered synchronously")
	requireWoken(t, c)
	require.NoError(t, c.Dispatch(neferclientmocks.NewMockHandler(t)))
	require.Equal(t, pasteResult{n: 1}, r)
}

func TestClipboardReadNoTextType(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000010, "image/png")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 10, r.deliver))
	require.Zero(t, r.n)
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, pasteResult{n: 1}, r)
	require.Empty(t, p.requests(0xff000010, 1), "no receive")
}

func TestClipboardReadBestMime(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000011, "STRING", "text/plain", "UTF8_STRING")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 10, r.deliver))
	mime, w := p.received(c, 0xff000011)
	require.Equal(t, "text/plain", mime)
	fl, err := unix.FcntlInt(uintptr(w), unix.F_GETFL, 0)
	require.NoError(t, err)
	require.Zero(t, fl&unix.O_NONBLOCK, "the source gets a blocking write end")
	_, err = unix.Write(w, []byte("héllo"))
	require.NoError(t, err)
	require.NoError(t, unix.Close(w))
	dispatchUntil(t, c, neferclientmocks.NewMockHandler(t), func() bool { return r.n > 0 })
	require.Equal(t, pasteResult{n: 1, data: []byte("héllo")}, r)
}

func TestClipboardReadLimit(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000012, "text/plain;charset=utf-8")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver))
	_, w := p.received(c, 0xff000012)
	defer unix.Close(w)
	_, err := unix.Write(w, []byte("abcdefgh"))
	require.NoError(t, err)
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return r.n > 0 })
	require.Equal(t, pasteResult{n: 1, data: []byte("abcde")}, r)
}

func TestClipboardReadEmpty(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000013, "text/plain")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver))
	_, w := p.received(c, 0xff000013)
	require.NoError(t, unix.Close(w))
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return r.n > 0 })
	require.Equal(t, pasteResult{n: 1}, r)
}

func TestClipboardReadCancelled(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000014, "text/plain")
	ctx, cancel := context.WithCancel(context.Background())
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(ctx, 4, r.deliver))
	_, w := p.received(c, 0xff000014)
	defer unix.Close(w)
	cancel()
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return r.n > 0 })
	require.ErrorIs(t, r.err, context.Canceled)
	_, err := unix.Write(w, []byte("late"))
	require.ErrorIs(t, err, unix.EPIPE, "read end closed")
	require.NoError(t, c.Roundtrip())
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, 1, r.n)
}

func TestClipboardReadContextDone(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000015, "text/plain")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(ctx, 4, r.deliver))
	require.Zero(t, r.n)
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, 1, r.n)
	require.ErrorIs(t, r.err, context.Canceled)
}

func TestClipboardReadClosed(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000016, "text/plain")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver))
	_, w := p.received(c, 0xff000016)
	defer unix.Close(w)
	require.NoError(t, c.Close())
	require.Equal(t, 1, r.n)
	require.ErrorIs(t, r.err, neferclient.ErrClosed)
	require.NoError(t, c.Close())
	require.Equal(t, 1, r.n)
}

func TestClipboardReadBounded(t *testing.T) {
	c, _, _, _ := clipSetup(t)
	var r pasteResult
	for range 4 {
		require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver))
	}
	require.ErrorIs(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver), neferclient.ErrClipboardBusy)
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, 4, r.n)
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver))
}

func TestClipboardReadSyncErrors(t *testing.T) {
	c, _, _, _ := clipSetup(t)
	nop := func([]byte, error) {}
	require.Error(t, c.Seat().ReadClipboardText(context.Background(), -1, nop))
	require.Error(t, c.Seat().ReadClipboardText(context.Background(), 1, nil))
	c2, _, _, _ := seatSetup(t)
	require.ErrorIs(t, c2.Seat().ReadClipboardText(context.Background(), 1, nop), neferclient.ErrNoClipboard)
}

// TestClipboardSelfRoundTrip copies, then pastes our own selection: the
// compositor hands our receive descriptor to our source, and both ends run
// in Dispatch.
func TestClipboardSelfRoundTrip(t *testing.T) {
	text := bytes.Repeat([]byte("round trip "), 20000) // 220 KB
	c, p, src := copySetup(t, text)
	p.selectOffer(c, 0xff000020, "text/plain;charset=utf-8", "text/plain")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), len(text), r.deliver))
	mime, w := p.received(c, 0xff000020)
	_, _, err := p.srv.conn.WriteMsgUnix(frame(src, 1, appendStr(nil, mime)), unix.UnixRights(w), nil)
	require.NoError(t, err)
	require.NoError(t, unix.Close(w))
	dispatchUntil(t, c, neferclientmocks.NewMockHandler(t), func() bool { return r.n > 0 })
	require.NoError(t, r.err)
	require.True(t, bytes.Equal(text, r.data), "got %d bytes", len(r.data))
	require.Zero(t, c.Seat().ClipboardTransfers())
}

func TestClipboardReadSeatRemoved(t *testing.T) {
	c, srv, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000030, "text/plain")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver))
	_, w := p.received(c, 0xff000030)
	defer unix.Close(w)
	srv.remove(seatGlobal)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return r.n > 0 })
	require.Equal(t, 1, r.n)
	require.ErrorIs(t, r.err, neferclient.ErrClosed)
	_, err := unix.Write(w, []byte("x"))
	require.ErrorIs(t, err, unix.EPIPE)
}

// TestClipboardReadCancelAndEOF queues EOF and cancellation for one Dispatch:
// exactly one delivery.
func TestClipboardReadCancelAndEOF(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000031, "text/plain")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(ctx, 4, r.deliver))
	_, w := p.received(c, 0xff000031)
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Zero(t, c.QueueLen())
	_, err := unix.Write(w, []byte("ok"))
	require.NoError(t, err)
	require.NoError(t, unix.Close(w))
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for c.QueueLen() < 2 {
		require.True(t, time.Now().Before(deadline), "events never queued")
		time.Sleep(time.Millisecond)
	}
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, 1, r.n)
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, 1, r.n)
}

func TestClipboardReadOfferReplaced(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	p.selectOffer(c, 0xff000032, "text/plain")
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 10, r.deliver))
	_, w := p.received(c, 0xff000032)
	p.selectOffer(c, 0xff000033, "text/plain")
	_, err := unix.Write(w, []byte("kept"))
	require.NoError(t, err)
	require.NoError(t, unix.Close(w))
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return r.n > 0 })
	require.Equal(t, pasteResult{n: 1, data: []byte("kept")}, r)
}
