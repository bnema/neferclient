package capture

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestListerCloseStopsThenDestroysList(t *testing.T) {
	m := newMocktoplevelList(t)
	m.EXPECT().Stop().Return(nil).Once()
	m.EXPECT().Destroy().Return(nil).Once()
	l := newLister(m)

	require.NoError(t, l.Close())
	require.NoError(t, l.Close()) // idempotent: no further requests
}

func TestListerCloseReportsFirstError(t *testing.T) {
	want := errors.New("stop failed")
	m := newMocktoplevelList(t)
	m.EXPECT().Stop().Return(want).Once()
	m.EXPECT().Destroy().Return(nil).Once()

	require.ErrorIs(t, newLister(m).Close(), want)
}
