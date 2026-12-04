package cli

import (
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"

	"github.com/stretchr/testify/require"
)

// Options tagged expose:"-" are known (not reported as unknown when set) but
// not listed by defaultenv. No option of this build is hidden: every known
// variable is listed.
func TestDefaultEnvHiddenVars(t *testing.T) {
	_, meta, err := config.GetConfig(nil, "")
	require.NoError(t, err)
	require.Contains(t, meta.KnownEnvVars, "CENTRIFUGO_BROKER_TYPE")
	for name, info := range meta.KnownEnvVars {
		require.False(t, info.Hidden, name)
	}
}
