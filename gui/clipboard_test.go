package gui

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestClipboardWriteText(t *testing.T) {
	seat := newMockclipboardSeat(t)
	want := errors.New("no serial")
	seat.EXPECT().SetClipboardText([]byte("hi")).Return(want).Once()
	require.ErrorIs(t, (&Clipboard{seat: seat}).WriteText([]byte("hi")), want)
}

func TestClipboardReadTextAsync(t *testing.T) {
	seat := newMockclipboardSeat(t)
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, 1)
	var got []byte
	deliver := func(b []byte, _ error) { got = b }
	seat.EXPECT().ReadClipboardText(ctx, 42, mock.Anything).
		Run(func(_ context.Context, _ int, d func([]byte, error)) { d([]byte("x"), nil) }).
		Return(nil).Once()
	require.NoError(t, (&Clipboard{seat: seat}).ReadTextAsync(ctx, 42, deliver))
	require.Equal(t, []byte("x"), got, "deliver forwarded")

	want := errors.New("busy")
	seat.EXPECT().ReadClipboardText(ctx, 1, mock.Anything).Return(want).Once()
	require.ErrorIs(t, (&Clipboard{seat: seat}).ReadTextAsync(ctx, 1, deliver), want)
}
