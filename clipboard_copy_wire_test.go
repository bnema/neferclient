package neferclient_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"bnema.dev/neferclient"
	neferclientmocks "bnema.dev/neferclient/mocks"
)

// requests returns the recorded requests on obj with opcode op.
func (p *dataPeer) requests(obj uint32, op uint16) [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out [][]byte
	for _, r := range p.reqs {
		if r.obj == obj && r.op == op {
			out = append(out, r.body)
		}
	}
	return out
}

// sources returns the wl_data_source ids created on the manager, in order.
func (p *dataPeer) sources() []uint32 {
	var ids []uint32
	for _, b := range p.requests(p.device-1, 0) {
		ids = append(ids, binary.LittleEndian.Uint32(b))
	}
	return ids
}

// press focuses the keyboard on surf and presses a key with serial.
func (p *dataPeer) press(c *neferclient.Conn, surf, serial uint32) {
	p.t.Helper()
	_, kb := p.ids()
	p.keyboardEnter(kb, surf)
	b := appendU32(appendU32(nil, serial), 0)
	p.srv.write(frame(kb, 3, appendU32(appendU32(b, 30), 1)))
	require.NoError(p.t, c.Roundtrip())
	dispatchUntil(p.t, c, neferclient.NopHandler{}, func() bool {
		_, _, _, _, _, v := c.Seat().ClipboardState()
		return v == serial
	})
}

// send asks source to write into a new pipe and returns its read end.
func (p *dataPeer) send(source uint32) *os.File {
	p.t.Helper()
	r, w, err := os.Pipe()
	require.NoError(p.t, err)
	p.t.Cleanup(func() { _ = r.Close() })
	_, _, err = p.srv.conn.WriteMsgUnix(frame(source, 1, appendStr(nil, "text/plain")), unix.UnixRights(int(w.Fd())), nil)
	require.NoError(p.t, err)
	require.NoError(p.t, w.Close())
	return r
}

// copySetup has a selection source of ours with text set after a key press.
func copySetup(t *testing.T, text []byte) (*neferclient.Conn, *dataPeer, uint32) {
	t.Helper()
	c, _, p, s := clipSetup(t)
	p.press(c, s.SurfaceObjectID(), 41)
	require.NoError(t, c.Seat().SetClipboardText(text))
	require.NoError(t, c.Roundtrip())
	src := p.sources()
	require.Len(t, src, 1)
	return c, p, src[0]
}

func TestClipboardSetNeedsSerial(t *testing.T) {
	c, _, _, _ := clipSetup(t)
	require.ErrorIs(t, c.Seat().SetClipboardText([]byte("x")), neferclient.ErrNoInputSerial)
}

func TestClipboardSetWithoutDevice(t *testing.T) {
	c, _, _, _ := seatSetup(t)
	require.ErrorIs(t, c.Seat().SetClipboardText([]byte("x")), neferclient.ErrNoClipboard)
}

func TestClipboardSetSelection(t *testing.T) {
	text := []byte("hello")
	c, p, src := copySetup(t, text)
	text[0] = 'X' // the caller may reuse its slice
	var mimes []string
	for _, b := range p.requests(src, 0) {
		n := binary.LittleEndian.Uint32(b)
		mimes = append(mimes, string(b[4:4+n-1]))
	}
	require.Equal(t, []string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "TEXT", "STRING"}, mimes)
	sel := p.requests(p.device, 1)
	require.Len(t, sel, 1)
	require.Equal(t, src, binary.LittleEndian.Uint32(sel[0]))
	require.Equal(t, uint32(41), binary.LittleEndian.Uint32(sel[0][4:]))

	r := p.send(src)
	require.NoError(t, c.Roundtrip())
	h := neferclientmocks.NewMockHandler(t) // no Error expected
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 0 })
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Equal(t, "hello", string(got))
}

func TestClipboardLargeTransfer(t *testing.T) {
	text := bytes.Repeat([]byte("0123456789abcdef"), 40000) // 640 KB, beyond any pipe buffer
	c, p, src := copySetup(t, text)
	r := p.send(src)
	require.NoError(t, c.Roundtrip())
	h := neferclientmocks.NewMockHandler(t)
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 1 }) // pipe full: parked on EPOLLOUT

	got := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); got <- b }()
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 0 })
	select {
	case b := <-got:
		require.True(t, bytes.Equal(text, b), "got %d bytes", len(b))
	case <-time.After(5 * time.Second):
		t.Fatal("reader never saw EOF")
	}
}

func TestClipboardReceiverGone(t *testing.T) {
	text := bytes.Repeat([]byte("x"), 1<<20)
	c, p, src := copySetup(t, text)
	r := p.send(src)
	require.NoError(t, c.Roundtrip())
	h := neferclientmocks.NewMockHandler(t)
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 1 })
	require.NoError(t, r.Close()) // EPIPE on the next write
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 0 })
}

func TestClipboardSourceReplacedAndCancelled(t *testing.T) {
	c, p, first := copySetup(t, []byte("a"))
	require.NoError(t, c.Seat().SetClipboardText([]byte("b")))
	require.NoError(t, c.Roundtrip())
	src := p.sources()
	require.Len(t, src, 2)
	require.Len(t, p.requests(first, 1), 1, "replaced source destroyed")

	p.srv.write(frame(src[1], 2, nil)) // cancelled
	require.NoError(t, c.Roundtrip())
	h := neferclientmocks.NewMockHandler(t)
	require.NoError(t, c.Dispatch(h))
	require.NoError(t, c.Roundtrip()) // the destroy reached the peer
	require.Len(t, p.requests(src[1], 1), 1, "cancelled source destroyed")

	// A send for a dead source closes the descriptor.
	r := p.send(src[1])
	require.NoError(t, c.Roundtrip())
	require.NoError(t, c.Dispatch(h))
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Empty(t, b)
}

func TestClipboardCloseClosesTransfers(t *testing.T) {
	text := bytes.Repeat([]byte("x"), 1<<20)
	c, p, src := copySetup(t, text)
	r := p.send(src)
	require.NoError(t, c.Roundtrip())
	h := neferclientmocks.NewMockHandler(t)
	h.EXPECT().Error(mock.Anything).Maybe()
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 1 })
	require.NoError(t, c.Close())
	b, err := io.ReadAll(r) // EOF proves the write end was closed
	require.NoError(t, err)
	require.Less(t, len(b), len(text))
}

func TestClipboardTransfersBounded(t *testing.T) {
	text := bytes.Repeat([]byte("x"), 1<<20)
	c, p, src := copySetup(t, text)
	h := neferclientmocks.NewMockHandler(t)
	first := p.send(src)
	for range 8 {
		p.send(src)
	}
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 8 })
	b, err := io.ReadAll(first) // the oldest was closed for the ninth
	require.NoError(t, err)
	require.Less(t, len(b), len(text))
}

func TestClipboardStaleSendClosed(t *testing.T) {
	c, p, src := copySetup(t, []byte("old"))
	r := p.send(src)
	require.NoError(t, c.Roundtrip()) // queued, not dispatched
	require.NoError(t, c.Seat().SetClipboardText([]byte("new")))
	h := neferclientmocks.NewMockHandler(t)
	require.NoError(t, c.Dispatch(h))
	require.Zero(t, c.Seat().ClipboardTransfers())
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Empty(t, b)
}

func TestClipboardSeatRemovedClosesTransfers(t *testing.T) {
	text := bytes.Repeat([]byte("x"), 1<<20)
	c, p, src := copySetup(t, text)
	r := p.send(src)
	require.NoError(t, c.Roundtrip())
	h := neferclientmocks.NewMockHandler(t)
	dispatchUntil(t, c, h, func() bool { return c.Seat().ClipboardTransfers() == 1 })
	p.srv.remove(seatGlobal)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return c.Seat().ClipboardTransfers() == 0 })
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	require.Less(t, len(b), len(text))
	require.NoError(t, c.Roundtrip())
	require.Len(t, p.requests(src, 1), 1, "source destroyed")
}
