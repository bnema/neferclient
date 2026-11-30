package neferclient_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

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
		return c.Seat().ClipboardState().Sel == id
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

// TestClipboardReadNothing covers the reads that end with (nil, nil): the
// outcome waits for a woken Dispatch, never ReadClipboardText itself.
func TestClipboardReadNothing(t *testing.T) {
	tests := []struct {
		name    string
		mimes   []string // nil: no selection
		closeW  bool     // the source closes its pipe at once
		receive bool     // a receive request is expected
	}{
		{name: "no selection"},
		{name: "no text type", mimes: []string{"image/png"}},
		{name: "empty", mimes: []string{"text/plain"}, closeW: true, receive: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, p, _ := clipSetup(t)
			const offer = 0xff000010
			if tt.mimes != nil {
				p.selectOffer(c, offer, tt.mimes...)
			}
			for len(c.Wake()) > 0 {
				<-c.Wake()
			}
			var r pasteResult
			require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 10, r.deliver))
			require.Zero(t, r.n, "never delivered synchronously")
			if tt.receive {
				_, w := p.received(c, offer)
				require.NoError(t, unix.Close(w))
			} else {
				requireWoken(t, c)
				require.NoError(t, c.Roundtrip())
				require.Empty(t, p.requests(offer, 1), "no receive")
			}
			dispatchUntil(t, c, neferclientmocks.NewMockHandler(t), func() bool { return r.n > 0 })
			require.Equal(t, pasteResult{n: 1}, r)
		})
	}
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
	eventually(t, func() bool { return c.QueueLen() >= 2 }, "EOF and cancel queued")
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

func TestClipboardReadSettledThenClose(t *testing.T) {
	c, _, _, _ := clipSetup(t)
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, r.deliver)) // settles: no selection
	require.NoError(t, c.Close())
	require.Equal(t, pasteResult{n: 1}, r, "the settled outcome, not ErrClosed")
}

// TestClipboardReuseDuringRelease locks in that a deliver running while the
// seat is released cannot copy or paste on the dying device.
func TestClipboardReuseDuringRelease(t *testing.T) {
	c, srv, p, s := clipSetup(t)
	p.press(c, s.SurfaceObjectID(), 7)
	p.selectOffer(c, 0xff000050, "text/plain")
	var setErr, readErr error
	n := 0
	deliver := func([]byte, error) {
		n++
		setErr = c.Seat().SetClipboardText([]byte("x"))
		readErr = c.Seat().ReadClipboardText(context.Background(), 1, func([]byte, error) {})
	}
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 4, deliver))
	_, w := p.received(c, 0xff000050)
	defer unix.Close(w)
	srv.remove(seatGlobal)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return n > 0 })
	require.ErrorIs(t, setErr, neferclient.ErrNoClipboard)
	require.ErrorIs(t, readErr, neferclient.ErrNoClipboard)
}

// TestClipboardOfferIDReused reads a selection whose offer id belonged to a
// destroyed selection.
func TestClipboardOfferIDReused(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	const id = 0xff000060
	p.selectOffer(c, id, "text/plain")
	p.selection(0)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return c.Seat().ClipboardState().Sel == 0 })
	p.waitDestroyed(t, id)

	p.selectOffer(c, id, "UTF8_STRING")
	require.Equal(t, uint32(1<<2), c.Seat().ClipboardState().Mimes)
	var r pasteResult
	require.NoError(t, c.Seat().ReadClipboardText(context.Background(), 10, r.deliver))
	mime, w := p.received(c, id)
	require.Equal(t, "UTF8_STRING", mime)
	_, err := unix.Write(w, []byte("again"))
	require.NoError(t, err)
	require.NoError(t, unix.Close(w))
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return r.n > 0 })
	require.Equal(t, pasteResult{n: 1, data: []byte("again")}, r)
}
