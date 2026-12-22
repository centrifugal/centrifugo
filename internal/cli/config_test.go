package cli

import (
	"os"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"

	"github.com/stretchr/testify/require"
)

func TestGetServerConfigLoadsDotEnv(t *testing.T) {
	t.Chdir(t.TempDir())
	// Registers the cleanup of the variable .env is going to set.
	t.Setenv("CENTRIFUGO_VAR_DOTENV_SECRET", "")
	require.NoError(t, os.Unsetenv("CENTRIFUGO_VAR_DOTENV_SECRET"))
	require.NoError(t, os.WriteFile("config.json", []byte(`{"client":{"token":{"hmac_secret_key":"${CENTRIFUGO_VAR_DOTENV_SECRET}"}}}`), 0o600))

	_, _, err := getServerConfig(nil, "config.json")
	require.ErrorContains(t, err, `"CENTRIFUGO_VAR_DOTENV_SECRET" not found`)

	require.NoError(t, os.WriteFile(".env", []byte("CENTRIFUGO_VAR_DOTENV_SECRET=abc\n"), 0o600))
	cfg, _, err := getServerConfig(nil, "config.json")
	require.NoError(t, err)
	require.Equal(t, "abc", cfg.Client.Token.HMACSecretKey)
}

func TestValidateBaseConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("config.json", []byte(`{"broker":{"enabled":true,"type":"${CENTRIFUGO_VAR_BROKER}"}}`), 0o600))
	require.ErrorContains(t, validateBaseConfig("config.json"), `"CENTRIFUGO_VAR_BROKER" not found`)

	t.Setenv("CENTRIFUGO_VAR_BROKER", "redis")
	require.NoError(t, validateBaseConfig("config.json"))
	cfg, _, err := config.GetBaseConfig("config.json")
	require.NoError(t, err)
	require.Equal(t, "${CENTRIFUGO_VAR_BROKER}", cfg.Broker.Type)

	t.Setenv("CENTRIFUGO_VAR_BROKER", "unknown")
	require.ErrorContains(t, validateBaseConfig("config.json"), "unknown broker")
}
