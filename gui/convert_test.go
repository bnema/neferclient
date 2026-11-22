package gui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"bnema.dev/neferclient"
	"bnema.dev/nefergui"
)

func TestPointerInput(t *testing.T) {
	const mods = nefergui.ModShift | nefergui.ModCapsLock
	tests := []struct {
		name string
		ev   neferclient.PointerEvent
		zoom float64
		want nefergui.Input
		ok   bool
	}{
		{"enter", neferclient.PointerEvent{Kind: neferclient.PointerEnter, X: 20, Y: 40}, 2,
			nefergui.Input{Kind: nefergui.InputPointerMotion, X: 10, Y: 20}, true},
		{"motion", neferclient.PointerEvent{Kind: neferclient.PointerMotion, X: 20, Y: 40}, 2,
			nefergui.Input{Kind: nefergui.InputPointerMotion, X: 10, Y: 20}, true},
		{"leave", neferclient.PointerEvent{Kind: neferclient.PointerLeave, X: 20, Y: 40}, 2,
			nefergui.Input{Kind: nefergui.InputPointerLeave, X: 10, Y: 20}, true},
		{"press carries mods", neferclient.PointerEvent{Kind: neferclient.PointerButton, X: 4, Y: 6, Button: 272, Pressed: true}, 2,
			nefergui.Input{Kind: nefergui.InputPointerPress, X: 2, Y: 3, Button: 272, Pressed: true, Modifiers: mods}, true},
		{"release has no mods", neferclient.PointerEvent{Kind: neferclient.PointerButton, X: 4, Y: 6, Button: 272}, 2,
			nefergui.Input{Kind: nefergui.InputPointerRelease, X: 2, Y: 3, Button: 272}, true},
		{"zoomed finger axis", neferclient.PointerEvent{Kind: neferclient.PointerAxis, X: 8, Y: 8, DX: 3, DY: -6,
			Source: neferclient.AxisSourceFinger, Time: 1500}, 1.5,
			nefergui.Input{Kind: nefergui.InputPointerAxis, X: 8 / 1.5, Y: 8 / 1.5, DX: 2, DY: -4,
				Source: nefergui.AxisSourceFinger, Time: 1500 * time.Millisecond}, true},
		{"zoomed continuous axis", neferclient.PointerEvent{Kind: neferclient.PointerAxis, DY: 4,
			Source: neferclient.AxisSourceContinuous}, 2,
			nefergui.Input{Kind: nefergui.InputPointerAxis, DY: 2, Source: nefergui.AxisSourceContinuous}, true},
		{"zoomed wheel axis", neferclient.PointerEvent{Kind: neferclient.PointerAxis, DY: 15, Value120Y: 120,
			Source: neferclient.AxisSourceWheel, Time: 7}, 2,
			nefergui.Input{Kind: nefergui.InputPointerAxis, DY: 15, Value120Y: 120,
				Source: nefergui.AxisSourceWheel, Time: 7 * time.Millisecond}, true},
		{"zoomed wheel tilt axis", neferclient.PointerEvent{Kind: neferclient.PointerAxis, DX: 15, Value120X: -240,
			Source: neferclient.AxisSourceWheelTilt}, 2,
			nefergui.Input{Kind: nefergui.InputPointerAxis, DX: 15, Value120X: -240, Source: nefergui.AxisSourceWheelTilt}, true},
		{"stop-only frame", neferclient.PointerEvent{Kind: neferclient.PointerAxis, StopX: true, StopY: true,
			Source: neferclient.AxisSourceFinger, Time: 9}, 1,
			nefergui.Input{Kind: nefergui.InputPointerAxis, StopX: true, StopY: true,
				Source: nefergui.AxisSourceFinger, Time: 9 * time.Millisecond}, true},
		{"zoom 0 is 1", neferclient.PointerEvent{Kind: neferclient.PointerMotion, X: 5, Y: 7}, 0,
			nefergui.Input{Kind: nefergui.InputPointerMotion, X: 5, Y: 7}, true},
		{"negative zoom is 1", neferclient.PointerEvent{Kind: neferclient.PointerAxis, DY: 3}, -2,
			nefergui.Input{Kind: nefergui.InputPointerAxis, DY: 3}, true},
		{"unknown kind", neferclient.PointerEvent{Kind: 0, X: 5}, 1, nefergui.Input{}, false},
		{"unknown high kind", neferclient.PointerEvent{Kind: 200, X: 5}, 1, nefergui.Input{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := PointerInput(&tt.ev, tt.zoom, mods)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestModifiers(t *testing.T) {
	tests := []struct {
		in   neferclient.Modifiers
		want nefergui.Modifiers
	}{
		{0, 0},
		{neferclient.ModShift, nefergui.ModShift},
		{neferclient.ModCtrl, nefergui.ModCtrl},
		{neferclient.ModAlt, nefergui.ModAlt},
		{neferclient.ModSuper, nefergui.ModSuper},
		{neferclient.ModCapsLock, nefergui.ModCapsLock},
		{neferclient.ModNumLock, nefergui.ModNumLock},
		{1 << 6, 0},
		{1 << 7, 0},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Modifiers(tt.in), "modifiers %#x", tt.in)
	}
}

func TestKeyInput(t *testing.T) {
	all := neferclient.ModShift | neferclient.ModCtrl | neferclient.ModAlt | neferclient.ModSuper |
		neferclient.ModCapsLock | neferclient.ModNumLock
	text := []byte("a")
	ev := neferclient.KeyEvent{Keycode: 30, Keysym: 0x61, Modifiers: all | 1<<7, Pressed: true, Repeat: true, Text: text}
	got := KeyInput(&ev)
	assert.Equal(t, nefergui.Input{
		Kind: nefergui.InputKey, Keysym: 0x61, Text: text, Pressed: true, Repeat: true,
		Modifiers: nefergui.ModShift | nefergui.ModCtrl | nefergui.ModAlt | nefergui.ModSuper |
			nefergui.ModCapsLock | nefergui.ModNumLock,
	}, got)
	assert.Same(t, &text[0], &got.Text[0], "Text aliases the event")

	rel := neferclient.KeyEvent{Keysym: 0x61}
	assert.Equal(t, nefergui.Input{Kind: nefergui.InputKey, Keysym: 0x61}, KeyInput(&rel))
}

func TestAxisSource(t *testing.T) {
	tests := []struct {
		in   neferclient.AxisSource
		want nefergui.AxisSource
	}{
		{neferclient.AxisSourceUnknown, nefergui.AxisSourceUnknown},
		{neferclient.AxisSourceWheel, nefergui.AxisSourceWheel},
		{neferclient.AxisSourceFinger, nefergui.AxisSourceFinger},
		{neferclient.AxisSourceContinuous, nefergui.AxisSourceContinuous},
		{neferclient.AxisSourceWheelTilt, nefergui.AxisSourceWheelTilt},
		{99, nefergui.AxisSourceUnknown},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, AxisSource(tt.in), "source %d", tt.in)
	}
}

func TestCursor(t *testing.T) {
	tests := []struct {
		in   nefergui.Cursor
		want neferclient.CursorShape
	}{
		{nefergui.CursorDefault, neferclient.CursorDefault},
		{nefergui.CursorPointer, neferclient.CursorPointer},
		{nefergui.CursorText, neferclient.CursorText},
		{nefergui.CursorNotAllowed, neferclient.CursorNotAllowed},
		{nefergui.CursorColResize, neferclient.CursorColResize},
		{nefergui.CursorRowResize, neferclient.CursorRowResize},
		{200, neferclient.CursorDefault},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Cursor(tt.in), "cursor %d", tt.in)
	}
}

func TestRendererConfig(t *testing.T) {
	fb := &neferclient.Feedback{MainDevice: 0xe280, Formats: []neferclient.Format{
		{FourCC: 0x34325241, Modifier: 0}, {FourCC: 0x34325258, Modifier: 0x0100000000000001}, {FourCC: 0x34325241, Modifier: 7},
	}}
	base := nefergui.RendererConfig{MainDevice: 1, Formats: []nefergui.Format{{FourCC: 1}}, Styles: "app.css", Transparent: true}
	got := RendererConfig(fb, base)
	assert.Equal(t, nefergui.RendererConfig{MainDevice: 0xe280, Styles: "app.css", Transparent: true, Formats: []nefergui.Format{
		{FourCC: 0x34325241, Modifier: 0}, {FourCC: 0x34325258, Modifier: 0x0100000000000001}, {FourCC: 0x34325241, Modifier: 7},
	}}, got)
	assert.Equal(t, []nefergui.Format{{FourCC: 1}}, base.Formats, "base is not modified")
	fb.Formats[0].FourCC = 0
	assert.Equal(t, uint32(0x34325241), got.Formats[0].FourCC, "formats are copied")
}

func TestAllocConverters(t *testing.T) {
	pev := neferclient.PointerEvent{Kind: neferclient.PointerAxis, DX: 1, DY: 2, Source: neferclient.AxisSourceFinger}
	kev := neferclient.KeyEvent{Keysym: 0x61, Text: []byte("a"), Modifiers: neferclient.ModShift | neferclient.ModNumLock}
	var sink nefergui.Input
	var shape neferclient.CursorShape
	allocs := testing.AllocsPerRun(100, func() {
		sink, _ = PointerInput(&pev, 2, nefergui.ModCtrl)
		sink = KeyInput(&kev)
		sink.Modifiers |= Modifiers(neferclient.ModCapsLock)
		sink.Source = AxisSource(neferclient.AxisSourceWheel)
		shape = Cursor(nefergui.CursorText)
	})
	assert.Zero(t, allocs)
	_, _ = sink, shape
}
