package cli

import (
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"

	"github.com/stretchr/testify/require"
)

// Options tagged expose:"-" are known (not reported as unknown when set) but
// not listed by defaultenv. Which options are hidden depends on the build.
func TestDefaultEnvHiddenVars(t *testing.T) {
	_, meta, err := config.GetConfig(nil, "")
	require.NoError(t, err)
	info, ok := meta.KnownEnvVars["CENTRIFUGO_BROKER_TYPE"]
	require.True(t, ok)
	require.False(t, info.Hidden)
}
