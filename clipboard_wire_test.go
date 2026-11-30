package neferclient_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"bnema.dev/neferclient"
)

const dataGlobal = 10

// dataPeer is the compositor side of wl_data_device: it learns the device id
// and records the destroyed offers.
type dataPeer struct {
	*seatPeer
	mu        sync.Mutex
	device    uint32
	destroyed []uint32
	reqs      []wireReq // requests on client objects after setup
}

type wireReq struct {
	obj  uint32
	op   uint16
	body []byte
}

func clipSetup(t *testing.T) (*neferclient.Conn, *wireServer, *dataPeer, *neferclient.Surface) {
	t.Helper()
	return clipSetupVersion(t, 3)
}

// clipSetupVersion is clipSetup with wl_data_device_manager at version v.
func clipSetupVersion(t *testing.T, v uint32) (*neferclient.Conn, *wireServer, *dataPeer, *neferclient.Surface) {
	t.Helper()
	globals := append(append([]wireGlobal{}, seatGlobals...), wireGlobal{dataGlobal, "wl_data_device_manager", v})
	c, srv, sp, s := seatSetupGlobals(t, globals)
	p := &dataPeer{seatPeer: sp}
	srv.keepRequestFDs(t)
	srv.mu.Lock()
	prev := srv.hook
	mgr := srv.bound[dataGlobal].id
	srv.hook = func(obj uint32, op uint16, body []byte) {
		prev(obj, op, body)
		p.mu.Lock()
		defer p.mu.Unlock()
		if obj >= 0xff000000 && op == 2 && len(body) == 0 {
			p.destroyed = append(p.destroyed, obj)
		}
		p.reqs = append(p.reqs, wireReq{obj, op, slices.Clone(body)})
	}
	srv.mu.Unlock()
	require.NotZero(t, mgr)
	require.True(t, c.Seat().ClipboardState().Device)
	// get_data_device follows the manager bind, before this hook existed: the
	// device takes the next client id. The tests below fail if it does not.
	p.device = mgr + 1
	return c, srv, p, s
}

func (p *dataPeer) offer(id uint32, mimes ...string) {
	p.srv.write(frame(p.device, 0, appendU32(nil, id)))
	for _, m := range mimes {
		p.srv.write(frame(id, 0, appendStr(nil, m)))
	}
}

func (p *dataPeer) selection(id uint32) { p.srv.write(frame(p.device, 5, appendU32(nil, id))) }

func (p *dataPeer) enter(surf, id uint32) {
	b := appendU32(appendU32(nil, 9), surf)
	b = appendU32(appendU32(b, fixed(1)), fixed(2))
	p.srv.write(frame(p.device, 1, appendU32(b, id)))
}

func (p *dataPeer) waitDestroyed(t *testing.T, ids ...uint32) {
	t.Helper()
	var got []uint32
	eventually(t, func() bool {
		p.mu.Lock()
		got = slices.Clone(p.destroyed)
		p.mu.Unlock()
		return slices.Equal(got, ids)
	}, fmt.Sprintf("destroyed offers %v", ids))
}

// settle makes the client handle everything the peer sent so far.
func settle(t *testing.T, c *neferclient.Conn) {
	t.Helper()
	require.NoError(t, c.Roundtrip())
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
}

// TestClipboardDeviceBind checks when the data device is created: only with
// the global, and independently of the cursor-shape global.
func TestClipboardDeviceBind(t *testing.T) {
	var noShape []wireGlobal
	for _, g := range seatGlobals {
		if g.iface != "wp_cursor_shape_manager_v1" {
			noShape = append(noShape, g)
		}
	}
	tests := []struct {
		name    string
		globals []wireGlobal
		device  bool
	}{
		{"absent global", seatGlobals, false},
		{"without cursor shape", append(noShape, wireGlobal{dataGlobal, "wl_data_device_manager", 3}), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := connectSeatOnly(t, tt.globals)
			require.Equal(t, tt.device, c.Seat().ClipboardState().Device)
			require.NoError(t, c.SeatErr())
		})
	}
}

// connectSeatOnly connects and binds the seat without dispatching, so a bind
// failure is still pending in SeatErr.
func connectSeatOnly(t *testing.T, globals []wireGlobal) *neferclient.Conn {
	t.Helper()
	c, _ := connectWire(t, globals, surfaceOutputs)
	_, err := c.NewToplevel("clip", 64, 48)
	require.NoError(t, err)
	require.NotNil(t, c.Seat())
	return c
}

func TestClipboardSeatRemovedReleasesDevice(t *testing.T) {
	c, srv, p, _ := clipSetup(t)
	seat := c.Seat()
	p.offer(0xff000004, "text/plain")
	p.selection(0xff000004)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Sel == 0xff000004 })
	srv.remove(seatGlobal)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return !seat.ClipboardState().Device })
	p.waitDestroyed(t, 0xff000004)
	require.ErrorIs(t, seat.SetClipboardText([]byte("x")), neferclient.ErrNoClipboard)
	require.ErrorIs(t, seat.ReadClipboardText(context.Background(), 1, func([]byte, error) {}), neferclient.ErrNoClipboard)
}

// TestClipboardV1DeviceAbandoned checks that a version 1 data device, which
// has no release request, drops the events that arrive after the seat is
// gone instead of failing the connection on an unknown object.
func TestClipboardV1DeviceAbandoned(t *testing.T) {
	c, srv, p, _ := clipSetupVersion(t, 1)
	srv.remove(seatGlobal)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return !c.Seat().ClipboardState().Device })
	p.selection(0)
	settle(t, c)
	require.NoError(t, c.Roundtrip(), "the connection survives a late device event")
}

func TestClipboardSelectionReplaced(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	seat := c.Seat()
	p.offer(0xff000001, "text/plain", "image/png", "text/plain;charset=utf-8")
	p.selection(0xff000001)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Sel == 0xff000001 })
	st := seat.ClipboardState()
	require.Equal(t, uint32(0b11), st.Mimes)
	require.Zero(t, st.Fresh)

	p.offer(0xff000002, "UTF8_STRING")
	p.selection(0xff000002)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Sel == 0xff000002 })
	p.waitDestroyed(t, 0xff000001)

	p.selection(0) // cleared
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Sel == 0 })
	p.waitDestroyed(t, 0xff000001, 0xff000002)
}

func TestClipboardDragOfferDestroyed(t *testing.T) {
	c, _, p, s := clipSetup(t)
	seat := c.Seat()
	p.offer(0xff000003, "text/plain")
	p.enter(s.SurfaceObjectID(), 0xff000003)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Dnd == 0xff000003 })
	p.srv.write(frame(p.device, 2, nil)) // leave
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Dnd == 0 })
	p.waitDestroyed(t, 0xff000003)
}

// TestClipboardDragMimeIgnored checks that a type announced on the drag offer
// does not reach the selection.
func TestClipboardDragMimeIgnored(t *testing.T) {
	c, _, p, s := clipSetup(t)
	seat := c.Seat()
	p.selectOffer(c, 0xff000005, "text/plain")
	p.offer(0xff000006)
	p.enter(s.SurfaceObjectID(), 0xff000006)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return seat.ClipboardState().Dnd == 0xff000006 })
	p.srv.write(frame(0xff000006, 0, appendStr(nil, "text/plain;charset=utf-8")))
	settle(t, c)
	require.Equal(t, uint32(1<<1), seat.ClipboardState().Mimes)
}

func TestClipboardInputSerial(t *testing.T) {
	c, srv, p, s := clipSetup(t)
	seat := c.Seat()
	pointer, keyboard := p.ids()
	surf := s.SurfaceObjectID()
	serial := func() uint32 { return seat.ClipboardState().Serial }
	key := func(serial, state uint32) []byte {
		b := appendU32(appendU32(nil, serial), 0)
		return frame(keyboard, 3, appendU32(appendU32(b, 30), state))
	}

	srv.write(key(50, 1)) // no keyboard focus yet
	settle(t, c)
	require.Zero(t, serial(), "a press without focus is not ours")

	p.keyboardEnter(keyboard, surf)
	srv.write(key(55, 1))
	srv.write(key(56, 0))
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return serial() == 55 })
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, uint32(55), serial(), "a release keeps the press serial")

	b := appendU32(appendU32(nil, 60), surf)
	srv.write(frame(pointer, 0, appendU32(appendU32(b, fixed(1)), fixed(1)))) // enter
	srv.write(frame(pointer, 3, appendU32(appendU32(appendU32(appendU32(nil, 61), 1), 0x110), 1)))
	srv.write(frame(pointer, 3, appendU32(appendU32(appendU32(appendU32(nil, 62), 2), 0x110), 0)))
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return serial() == 61 })
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, uint32(61), serial())
}
