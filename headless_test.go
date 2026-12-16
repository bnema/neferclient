package neferclient_test

import (
	"context"
	"testing"
	"time"

	"bnema.dev/go-wayland-bindings/client/wayland"
	"github.com/stretchr/testify/require"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/internal/testheadless"
)

func TestHeadlessConnect(t *testing.T) {
	socket := testheadless.Start(t).Socket
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var c *neferclient.Conn
	var err error
	for { // the socket file exists before listen(); a refused dial is transient
		if c, err = neferclient.Connect(ctx, socket); err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	require.NoError(t, err)
	defer c.Close()

	// The compositor creates its virtual output just after the socket appears,
	// so it may arrive through OutputAdded instead of being there at Connect.
	for len(c.Outputs()) == 0 {
		select {
		case <-c.Wake():
			require.NoError(t, c.Dispatch(nil))
		case <-ctx.Done():
			t.Fatal("no output announced")
		}
	}
	outs := c.Outputs()
	for _, o := range outs {
		t.Logf("output %d name=%q scale=%d %dx%d", o.Global, o.Name, o.Scale, o.Width, o.Height)
		require.Positive(t, o.Width)
		require.Positive(t, o.Height)
		require.NotZero(t, o.Scale)
	}
	require.NoError(t, c.Roundtrip())

	comp, v, err := c.Bind[*wayland.Compositor](wayland.CompositorInterface, 4, wayland.NewCompositor)
	require.NoError(t, err)
	require.NotZero(t, v)
	surface, err := comp.CreateSurface()
	require.NoError(t, err)
	require.NoError(t, surface.Destroy())
	require.NoError(t, c.Roundtrip())
	require.NoError(t, c.Dispatch(nil))
	require.NoError(t, c.Close())
}
