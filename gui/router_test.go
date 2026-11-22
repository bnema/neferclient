package gui

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"bnema.dev/neferclient"
	neferclientmocks "bnema.dev/neferclient/mocks"
	guimocks "bnema.dev/neferclient/mocks/gui"
)

// routerSetup hosts surfaces 1 and 2 behind a mocked app handler. Every mock
// fails the test on a call it does not expect.
func routerSetup(t *testing.T) (*Router, *neferclientmocks.MockHandler, *guimocks.MockHosted, *guimocks.MockHosted) {
	app := neferclientmocks.NewMockHandler(t)
	a, b := guimocks.NewMockHosted(t), guimocks.NewMockHosted(t)
	a.EXPECT().ID().Return(1).Maybe()
	b.EXPECT().ID().Return(2).Maybe()
	r := NewRouter(app)
	r.Add(a)
	r.Add(b)
	return r, app, a, b
}

func TestRouterSurfaceThenApp(t *testing.T) {
	r, app, _, b := routerSetup(t)
	mock.InOrder(b.EXPECT().Configure(int32(10), int32(20)).Call.Once(), app.EXPECT().Configure(neferclient.SurfaceID(2), int32(10), int32(20)).Call.Once())
	mock.InOrder(b.EXPECT().Scale().Call.Once(), app.EXPECT().Scale(neferclient.SurfaceID(2), 1.5).Call.Once())
	mock.InOrder(b.EXPECT().FeedbackDone().Call.Once(), app.EXPECT().FeedbackDone(neferclient.SurfaceID(2)).Call.Once())
	mock.InOrder(b.EXPECT().Frame().Call.Once(), app.EXPECT().Frame(neferclient.SurfaceID(2)).Call.Once())
	mock.InOrder(b.EXPECT().KeyboardFocus(true).Call.Once(), app.EXPECT().KeyboardFocus(neferclient.SurfaceID(2), true).Call.Once())
	r.Configure(2, 10, 20)
	r.Scale(2, 1.5)
	r.FeedbackDone(2)
	r.Frame(2)
	r.KeyboardFocus(2, true)
}

func TestRouterUnhostedSurfaceReachesAppOnly(t *testing.T) {
	r, app, _, _ := routerSetup(t)
	app.EXPECT().Configure(neferclient.SurfaceID(9), int32(1), int32(1)).Once()
	app.EXPECT().Scale(neferclient.SurfaceID(9), 2.0).Once()
	app.EXPECT().FeedbackDone(neferclient.SurfaceID(9)).Once()
	app.EXPECT().Frame(neferclient.SurfaceID(9)).Once()
	app.EXPECT().KeyboardFocus(neferclient.SurfaceID(9), false).Once()
	r.Configure(9, 1, 1)
	r.Scale(9, 2)
	r.FeedbackDone(9)
	r.Frame(9)
	r.KeyboardFocus(9, false)
}

func TestRouterPointerAndKey(t *testing.T) {
	r, app, a, _ := routerSetup(t)
	pa := &neferclient.PointerEvent{Surface: 1, Kind: neferclient.PointerMotion}
	ka := &neferclient.KeyEvent{Surface: 1, Keysym: 0x61}
	a.EXPECT().Pointer(pa).Once()
	a.EXPECT().Key(ka).Once()
	r.Pointer(pa) // hosted: the app does not see it
	r.Key(ka)

	po := &neferclient.PointerEvent{Surface: 9, Kind: neferclient.PointerMotion}
	ko := &neferclient.KeyEvent{Surface: 9, Keysym: 0x61}
	app.EXPECT().Pointer(po).Once()
	app.EXPECT().Key(ko).Once()
	r.Pointer(po)
	r.Key(ko)
}

func TestRouterModifiersChanged(t *testing.T) {
	r, app, a, b := routerSetup(t)
	m := neferclient.ModCtrl | neferclient.ModNumLock
	a.EXPECT().ModifiersChanged(m).Once()
	b.EXPECT().ModifiersChanged(m).Once()
	app.EXPECT().ModifiersChanged(m).Once()
	r.ModifiersChanged(m)
}

func TestRouterFDReady(t *testing.T) {
	r, app, _, b := routerSetup(t)
	b.EXPECT().FDReady(uint64(2)<<32 | 5).Once()
	r.FDReady(uint64(2)<<32 | 5)
	app.EXPECT().FDReady(uint64(7)).Once() // high bits 0: a raw app id
	r.FDReady(7)
	r.FDReady(uint64(9)<<32 | 1) // removed or unknown surface: dropped
}

func TestRouterAppOnlyEvents(t *testing.T) {
	r, app, _, _ := routerSetup(t)
	out := &neferclient.Output{}
	err := errors.New("boom")
	app.EXPECT().OutputAdded(out).Once()
	app.EXPECT().OutputRemoved(uint32(4)).Once()
	app.EXPECT().Error(err).Once()
	app.EXPECT().Closed(neferclient.SurfaceID(1)).Once()
	app.EXPECT().PopupDone(neferclient.SurfaceID(1)).Once()
	app.EXPECT().Locked().Once()
	app.EXPECT().LockFinished().Once()
	app.EXPECT().SecretChanged(3).Once()
	r.OutputAdded(out)
	r.OutputRemoved(4)
	r.Error(err)
	r.Closed(1)
	r.PopupDone(1)
	r.Locked()
	r.LockFinished()
	r.SecretChanged(3)
}

func TestRouterAddRemove(t *testing.T) {
	r, app, a, _ := routerSetup(t)
	a2 := guimocks.NewMockHosted(t)
	a2.EXPECT().ID().Return(1).Maybe()
	r.Add(a2) // same id: replaces a
	assert.Len(t, r.hosted, 2)
	a2.EXPECT().Frame().Once()
	app.EXPECT().Frame(neferclient.SurfaceID(1)).Twice()
	r.Frame(1)

	r.Remove(1)
	assert.Len(t, r.hosted, 1)
	assert.Nil(t, r.hosted[:2][1], "the freed slot drops its reference")
	r.Frame(1) // app only
	r.Remove(42)
	_ = a
}

func TestAllocRouter(t *testing.T) {
	skipUnderRace(t)
	r, app, a, b := routerSetup(t)
	for _, h := range []*guimocks.MockHosted{a, b} {
		h.EXPECT().Frame().Maybe()
		h.EXPECT().Pointer(mock.Anything).Maybe()
		h.EXPECT().Key(mock.Anything).Maybe()
		h.EXPECT().FDReady(mock.Anything).Maybe()
		h.EXPECT().ModifiersChanged(mock.Anything).Maybe()
	}
	app.EXPECT().Frame(mock.Anything).Maybe()
	app.EXPECT().Pointer(mock.Anything).Maybe()
	app.EXPECT().FDReady(mock.Anything).Maybe()
	app.EXPECT().ModifiersChanged(mock.Anything).Maybe()
	pev := &neferclient.PointerEvent{Surface: 2, Kind: neferclient.PointerMotion}
	other := &neferclient.PointerEvent{Surface: 9, Kind: neferclient.PointerMotion}
	kev := &neferclient.KeyEvent{Surface: 2, Keysym: 0x61}
	assertNoAllocs(t, "router events", "gui.(*Router)", func() {
		r.Frame(2)
		r.Pointer(pev)
		r.Pointer(other)
		r.Key(kev)
		r.FDReady(uint64(2)<<32 | 1)
		r.FDReady(3)
		r.ModifiersChanged(neferclient.ModShift)
	})
}
