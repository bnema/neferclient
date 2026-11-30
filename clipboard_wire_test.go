package neferclient_test

import (
	"slices"
	"sync"
	"testing"
	"time"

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
	globals := append(append([]wireGlobal{}, seatGlobals...), wireGlobal{dataGlobal, "wl_data_device_manager", 3})
	c, srv, sp, s := seatSetupGlobals(t, globals)
	p := &dataPeer{seatPeer: sp}
	srv.mu.Lock()
	srv.keepFDs = true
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
	ok, _, _, _, _, _ := c.Seat().ClipboardState()
	require.True(t, ok)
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

func (p *dataPeer) waitDestroyed(t *testing.T, ids ...uint32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.mu.Lock()
		got := slices.Clone(p.destroyed)
		p.mu.Unlock()
		if slices.Equal(got, ids) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("destroyed offers %v, want %v", got, ids)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestClipboardDeviceAbsentGlobal(t *testing.T) {
	c, _, _, _ := connectSeatOnly(t, seatGlobals)
	ok, _, _, _, _, _ := c.Seat().ClipboardState()
	require.False(t, ok)
	require.NoError(t, c.SeatErr())
}

// TestClipboardDeviceWithoutCursorShape checks that the data device does not
// depend on the cursor-shape global.
func TestClipboardDeviceWithoutCursorShape(t *testing.T) {
	var globals []wireGlobal
	for _, g := range seatGlobals {
		if g.iface != "wp_cursor_shape_manager_v1" {
			globals = append(globals, g)
		}
	}
	globals = append(globals, wireGlobal{dataGlobal, "wl_data_device_manager", 3})
	c, _, _, _ := connectSeatOnly(t, globals)
	ok, _, _, _, _, _ := c.Seat().ClipboardState()
	require.True(t, ok)
	require.NoError(t, c.SeatErr())
}

// connectSeatOnly connects and binds the seat without dispatching, so a bind
// failure is still pending in SeatErr.
func connectSeatOnly(t *testing.T, globals []wireGlobal) (*neferclient.Conn, *wireServer, *neferclient.Surface, error) {
	t.Helper()
	c, srv := connectWire(t, globals, surfaceOutputs)
	s, err := c.NewToplevel("clip", 64, 48)
	require.NoError(t, err)
	require.NotNil(t, c.Seat())
	return c, srv, s, err
}

func TestClipboardSeatRemovedReleasesDevice(t *testing.T) {
	c, srv, p, _ := clipSetup(t)
	seat := c.Seat()
	p.offer(0xff000004, "text/plain")
	p.selection(0xff000004)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		_, sel, _, _, _, _ := seat.ClipboardState()
		return sel == 0xff000004
	})
	srv.remove(seatGlobal)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		ok, _, _, _, _, _ := seat.ClipboardState()
		return !ok
	})
	p.waitDestroyed(t, 0xff000004)
}

func TestClipboardSelectionReplaced(t *testing.T) {
	c, _, p, _ := clipSetup(t)
	seat := c.Seat()
	p.offer(0xff000001, "text/plain", "image/png", "text/plain;charset=utf-8")
	p.selection(0xff000001)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		_, sel, _, _, _, _ := seat.ClipboardState()
		return sel == 0xff000001
	})
	_, _, mimes, _, fresh, _ := seat.ClipboardState()
	require.Equal(t, uint32(0b11), mimes)
	require.Zero(t, fresh)

	p.offer(0xff000002, "UTF8_STRING")
	p.selection(0xff000002)
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		_, sel, _, _, _, _ := seat.ClipboardState()
		return sel == 0xff000002
	})
	p.waitDestroyed(t, 0xff000001)

	p.selection(0) // cleared
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		_, sel, _, _, _, _ := seat.ClipboardState()
		return sel == 0
	})
	p.waitDestroyed(t, 0xff000001, 0xff000002)
}

func TestClipboardDragOfferDestroyed(t *testing.T) {
	c, _, p, s := clipSetup(t)
	seat := c.Seat()
	p.offer(0xff000003, "text/plain")
	b := appendU32(appendU32(nil, 9), s.SurfaceObjectID())
	b = appendU32(appendU32(b, fixed(1)), fixed(2))
	p.srv.write(frame(p.device, 1, appendU32(b, 0xff000003))) // enter
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		_, _, _, dnd, _, _ := seat.ClipboardState()
		return dnd == 0xff000003
	})
	p.srv.write(frame(p.device, 2, nil)) // leave
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool {
		_, _, _, dnd, _, _ := seat.ClipboardState()
		return dnd == 0
	})
	p.waitDestroyed(t, 0xff000003)
}

func TestClipboardInputSerial(t *testing.T) {
	c, srv, p, s := clipSetup(t)
	seat := c.Seat()
	pointer, keyboard := p.ids()
	surf := s.SurfaceObjectID()
	serial := func() uint32 { _, _, _, _, _, v := seat.ClipboardState(); return v }

	p.keyboardEnter(keyboard, surf)
	key := appendU32(appendU32(nil, 55), 0)
	srv.write(frame(keyboard, 3, appendU32(appendU32(key, 30), 1))) // press
	release := appendU32(appendU32(nil, 56), 0)
	srv.write(frame(keyboard, 3, appendU32(appendU32(release, 30), 0)))
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return serial() == 55 })

	b := appendU32(appendU32(nil, 60), surf)
	srv.write(frame(pointer, 0, appendU32(appendU32(b, fixed(1)), fixed(1)))) // enter
	srv.write(frame(pointer, 3, appendU32(appendU32(appendU32(appendU32(nil, 61), 1), 0x110), 1)))
	srv.write(frame(pointer, 3, appendU32(appendU32(appendU32(appendU32(nil, 62), 2), 0x110), 0)))
	require.NoError(t, c.Roundtrip())
	dispatchUntil(t, c, neferclient.NopHandler{}, func() bool { return serial() == 61 })
	require.NoError(t, c.Dispatch(neferclient.NopHandler{}))
	require.Equal(t, uint32(61), serial())
}
