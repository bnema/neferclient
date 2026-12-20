package capture

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"bnema.dev/neferclient"
)

func TestOutputCapturerClose(t *testing.T) {
	src := newMockoutputSourceManager(t)
	src.EXPECT().Destroy().Return(nil).Once()
	cp := &OutputCapturer{src: src}
	require.NoError(t, cp.Close())
	require.NoError(t, cp.Close())
	var dst Frame
	require.ErrorIs(t, cp.Capture(context.Background(), 1, &dst), neferclient.ErrClosed)
}
