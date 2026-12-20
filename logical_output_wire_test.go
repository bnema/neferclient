package neferclient_test

import (
	"context"
	"encoding/binary"
	"testing"

	"bnema.dev/go-wayland-bindings/client/xdgoutput"
	"bnema.dev/neferclient"
	"github.com/stretchr/testify/require"
)

func logicalSizeFrame(id, w, h uint32) []byte {
	return frame(id, 1, appendU32(appendU32(nil, w), h))
}

func receiveWire[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal("timed out waiting for wire request")
		var zero T
		return zero
	}
}

func TestLogicalOutputSize(t *testing.T) {
	const managerGlobal, outputGlobal, hotplugGlobal = 10, 11, 12
	manager := wireGlobal{managerGlobal, xdgoutput.ZxdgOutputManagerInterface, 4}
	output := wireGlobal{outputGlobal, outputIface, 4}
	for _, tc := range []struct {
		name    string
		globals []wireGlobal
		late    bool
	}{
		{"manager-first", []wireGlobal{manager, output}, false},
		{"output-first", []wireGlobal{output, manager}, false},
		{"late-manager", []wireGlobal{output}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, srv := startWireServer(t, tc.globals, map[uint32]outputSpec{
				outputGlobal: {"DP-1", 2, 1920, 1080}, hotplugGlobal: {"DP-2", 2, 1920, 1080},
			})
			type child struct{ id, output uint32 }
			created := make(chan child, 4)
			destroys := make(chan uint32, 8)
			srv.mu.Lock()
			srv.hook = func(obj uint32, op uint16, body []byte) {
				srv.mu.Lock()
				mgr := srv.bound[managerGlobal]
				srv.mu.Unlock()
				switch {
				case obj == mgr.id && op == 1:
					xdg := binary.LittleEndian.Uint32(body)
					out := binary.LittleEndian.Uint32(body[4:])
					srv.write(logicalSizeFrame(xdg, 1280, 720))
					srv.write(frame(out, 2, nil))
					created <- child{xdg, out}
				case op == 0 && len(body) == 0:
					destroys <- obj
				}
			}
			srv.mu.Unlock()
			ctx := capCtx(t)
			c, err := neferclient.ConnectConn(ctx, client)
			require.NoError(t, err)
			t.Cleanup(func() { _ = c.Close() })
			checkSize := func(i int, w, h int32) {
				t.Helper()
				out := c.Outputs()[i]
				require.Equal(t, w, out.LogicalWidth)
				require.Equal(t, h, out.LogicalHeight)
			}
			if tc.late {
				checkSize(0, 960, 540)
				srv.announce(manager)
				dispatchUntil(t, c, nil, func() bool { return c.Outputs()[0].LogicalWidth == 1280 })
			}
			checkSize(0, 1280, 720)
			require.Equal(t, uint32(3), srv.waitBound(managerGlobal).version)
			initial := receiveWire(t, ctx, created)
			require.Equal(t, srv.waitBound(outputGlobal).id, initial.output)

			srv.write(logicalSizeFrame(initial.id, 1200, 700))
			require.NoError(t, c.Roundtrip())
			require.NoError(t, c.Dispatch(nil))
			checkSize(0, 1280, 720)
			srv.write(frame(initial.output, 2, nil))
			dispatchUntil(t, c, nil, func() bool { return c.Outputs()[0].LogicalWidth == 1200 })
			checkSize(0, 1200, 700)

			srv.announce(wireGlobal{hotplugGlobal, outputIface, 4})
			dispatchUntil(t, c, nil, func() bool { out := c.Outputs(); return len(out) == 2 && out[1].LogicalWidth == 1280 })
			hotplug := receiveWire(t, ctx, created)
			require.Equal(t, srv.waitBound(hotplugGlobal).id, hotplug.output)
			srv.remove(outputGlobal)
			dispatchUntil(t, c, nil, func() bool { return len(c.Outputs()) == 1 })
			checkSize(0, 1280, 720)
			require.NoError(t, c.Roundtrip())
			require.Equal(t, initial.id, receiveWire(t, ctx, destroys), "xdg_output.destroy precedes wl_output.release")
			require.Equal(t, initial.output, receiveWire(t, ctx, destroys))
			require.NoError(t, c.Close())
			require.Equal(t, hotplug.id, receiveWire(t, ctx, destroys), "surviving child destroyed first")
			require.Equal(t, srv.waitBound(managerGlobal).id, receiveWire(t, ctx, destroys), "manager destroy")
		})
	}
}

func TestLogicalOutputSizeFallback(t *testing.T) {
	c, _ := connectWire(t, []wireGlobal{{7, outputIface, 4}}, map[uint32]outputSpec{7: {"DP-1", 3, 100, 2}})
	out := c.Outputs()[0]
	require.Equal(t, int32(33), out.LogicalWidth)
	require.Equal(t, int32(1), out.LogicalHeight)
}

func TestLegacyXdgOutputManagerIgnored(t *testing.T) {
	c, srv := connectWire(t, []wireGlobal{{7, outputIface, 4}, {8, xdgoutput.ZxdgOutputManagerInterface, 2}},
		map[uint32]outputSpec{7: {"DP-1", 3, 100, 2}})
	srv.mu.Lock()
	_, bound := srv.bound[8]
	srv.mu.Unlock()
	require.False(t, bound)
	require.Equal(t, int32(33), c.Outputs()[0].LogicalWidth)
	require.Equal(t, int32(1), c.Outputs()[0].LogicalHeight)
}

func TestXdgOutputManagerReplacement(t *testing.T) {
	const oldGlobal, newGlobal, outputGlobal = 7, 8, 9
	c, srv := connectWire(t, []wireGlobal{{oldGlobal, xdgoutput.ZxdgOutputManagerInterface, 3}},
		map[uint32]outputSpec{outputGlobal: {"DP-1", 2, 100, 100}})
	old := srv.waitBound(oldGlobal)
	destroyed := make(chan uint32, 1)
	srv.mu.Lock()
	srv.hook = func(obj uint32, op uint16, body []byte) {
		if obj == old.id && op == 0 && len(body) == 0 {
			destroyed <- obj
		}
		srv.mu.Lock()
		replacement := srv.bound[newGlobal]
		srv.mu.Unlock()
		if obj == replacement.id && op == 1 && len(body) == 8 {
			srv.write(logicalSizeFrame(binary.LittleEndian.Uint32(body), 80, 60))
			srv.write(frame(binary.LittleEndian.Uint32(body[4:]), 2, nil))
		}
	}
	srv.mu.Unlock()
	srv.remove(oldGlobal)
	srv.announce(wireGlobal{newGlobal, xdgoutput.ZxdgOutputManagerInterface, 3})
	srv.announce(wireGlobal{outputGlobal, outputIface, 4})
	dispatchUntil(t, c, nil, func() bool {
		out := c.Outputs()
		return len(out) == 1 && out[0].LogicalWidth == 80
	})
	require.Equal(t, old.id, receiveWire(t, capCtx(t), destroyed))
	require.Equal(t, int32(60), c.Outputs()[0].LogicalHeight)
}
