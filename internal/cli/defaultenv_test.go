package cli

import (
	"reflect"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"

	"github.com/joho/godotenv"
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

func TestDefaultEnvStringListRoundTrip(t *testing.T) {
	const key = "CENTRIFUGO_CLIENT_ALLOWED_ORIGINS"
	origins := []string{"https://app.example.com", "https://docs.example.com"}
	value := valueToStringReflect(reflect.ValueOf(origins))
	env, err := godotenv.Unmarshal(key + "=" + value)
	require.NoError(t, err)

	t.Setenv(key, env[key])
	cfg, _, err := config.GetConfig(nil, "")
	require.NoError(t, err)
	require.Equal(t, origins, cfg.Client.AllowedOrigins)
}
