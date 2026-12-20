package capture

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLateEventsOfPreviousSessionDoNotTouchCurrent calls the handlers of the
// previous session's state directly: they must change nothing and queue no
// wake-up.
func TestLateEventsOfPreviousSessionDoNotTouchCurrent(t *testing.T) {
	cp := &copySession{signal: make(chan struct{}, 1)}
	cp.sess = [2]*sessState{newSessState(cp), newSessState(cp)}
	old, cur := cp.sess[0], cp.sess[1]
	cp.cur = cur

	old.onStopped()
	old.onReady()
	old.onBufferSize(9, 9)
	old.onShmFormat(formatARGB8888)
	old.onSessionDone()
	old.onFailed(1)

	require.Equal(t, capState{}, cur.st)
	require.Equal(t, capState{}, old.st, "a late event is dropped, not stored in the old state")
	require.Empty(t, cp.signal, "no wake-up for a late event")

	cur.onStopped()
	require.True(t, cur.st.stopped)
	require.Len(t, cp.signal, 1)
}
