package neferclient_test

import (
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bnema.dev/neferclient"
	"bnema.dev/neferclient/capture"
)

// These tests live here, not in capture/, because wireServer belongs to this
// external test package and a _test file cannot be imported.

const (
	listIface   = "ext_foreign_toplevel_list_v1"
	handleBase  = 0xff000000 // server-allocated ids
	opHClosed   = 0
	opHDone     = 1
	opHTitle    = 2
	opHAppID    = 3
	opHIdent    = 4
	opListTop   = 0
	handleOne   = handleBase
	handleTwo   = handleBase + 1
	listGlobal  = 9
	listVersion = 1
)

func connectLister(t *testing.T) (*neferclient.Conn, *wireServer, *capture.Lister, boundObject) {
	t.Helper()
	c, srv := connectWire(t, []wireGlobal{{listGlobal, listIface, listVersion}}, nil)
	l, err := capture.NewLister(c)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return c, srv, l, srv.waitBound(listGlobal)
}

// announce sends a complete toplevel: toplevel, title, app_id, identifier, done.
func announce(srv *wireServer, list boundObject, id uint32, appID, title, ident string) {
	srv.write(frame(list.id, opListTop, appendU32(nil, id)))
	srv.write(frame(id, opHTitle, appendStr(nil, title)))
	srv.write(frame(id, opHAppID, appendStr(nil, appID)))
	srv.write(frame(id, opHIdent, appendStr(nil, ident)))
	srv.write(frame(id, opHDone, nil))
}

func awaitToplevels(t *testing.T, l *capture.Lister, n int) []capture.Toplevel {
	t.Helper()
	eventually(t, func() bool {
		require.NoError(t, l.Dispatch())
		return len(l.Toplevels()) == n
	}, "toplevel count")
	return l.Toplevels()
}

func TestListerTwoToplevels(t *testing.T) {
	_, srv, l, list := connectLister(t)
	announce(srv, list, handleOne, "firefox", "Docs", "id-1")
	announce(srv, list, handleTwo, "kitty", "shell", "id-2")

	got := awaitToplevels(t, l, 2)
	require.Equal(t, "firefox", got[0].AppID)
	require.Equal(t, "Docs", got[0].Title)
	require.Equal(t, "id-1", got[0].Identifier)
	require.Equal(t, "kitty", got[1].AppID)
	require.Equal(t, "shell", got[1].Title)
	require.Equal(t, "id-2", got[1].Identifier)
	require.NotEqual(t, got[0].ID, got[1].ID)
}

func TestListerClosedRemoves(t *testing.T) {
	_, srv, l, list := connectLister(t)
	announce(srv, list, handleOne, "a", "A", "1")
	announce(srv, list, handleTwo, "b", "B", "2")
	awaitToplevels(t, l, 2)

	srv.write(frame(handleOne, opHClosed, nil))
	got := awaitToplevels(t, l, 1)
	require.Equal(t, "b", got[0].AppID)
}

func TestListerHidesUntilDone(t *testing.T) {
	_, srv, l, list := connectLister(t)
	srv.write(frame(list.id, opListTop, appendU32(nil, handleOne)))
	srv.write(frame(handleOne, opHTitle, appendStr(nil, "half")))
	announce(srv, list, handleTwo, "b", "B", "2")
	got := awaitToplevels(t, l, 1)
	require.Equal(t, "b", got[0].AppID)
}

func TestListerMissingGlobal(t *testing.T) {
	c, _ := connectWire(t, nil, nil)
	l, err := capture.NewLister(c)
	require.Nil(t, l)
	require.ErrorIs(t, err, capture.ErrUnsupported)
	var ce *neferclient.CapabilityError
	require.True(t, errors.As(err, &ce))
	require.Equal(t, listIface, ce.Name)
	require.ErrorIs(t, err, neferclient.ErrGlobalNotFound)
}

// TestAllocListerDispatch measures the steady state: done events for a known
// toplevel over the real socket, reader decode and parking, and Dispatch
// republishing the snapshot. Title strings are allocated by the generated
// decoder, so they are not part of the steady state.
func TestAllocListerDispatch(t *testing.T) {
	skipUnderRace(t)
	_, srv, l, list := connectLister(t)
	announce(srv, list, handleOne, "a", "A", "1")
	announce(srv, list, handleTwo, "b", "B", "2")
	awaitToplevels(t, l, 2)

	const events = 100
	var batch []byte
	for i := range events {
		batch = append(batch, frame(handleOne+uint32(i%2), opHDone, nil)...)
	}
	step := func() {
		if _, err := srv.conn.Write(batch); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for l.Pending() < events {
			if time.Now().After(deadline) {
				t.Fatalf("only %d of %d events parked", l.Pending(), events)
			}
			runtime.Gosched()
		}
		if err := l.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	step()
	step()
	require.Zero(t, testing.AllocsPerRun(50, step))
	require.Len(t, l.Toplevels(), 2)
}
