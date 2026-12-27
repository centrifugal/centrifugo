package cli

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/centrifugal/centrifuge"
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

func TestDefaultEnvValueRoundTrip(t *testing.T) {
	// References to these variables must not be replaced with values.
	t.Setenv("ABC", "from_env")
	for _, s := range []string{
		"", "$", "plain", "with space # not comment", "$ABC", "${ABC}", "$(ABC)", "$1", "$abc", "a$",
		`\$`, `\$ABC`, `\\$abc`, `a\b`, `a\nb`, `a\\b`, `say "hi" now`, `"start`, "it's",
		"line1\nline2", "a\r\nb", "tab\there", "a `id` b", "ünï", `p$ABC\d"q`,
	} {
		t.Run(s, func(t *testing.T) {
			env, err := godotenv.Unmarshal("ABC=x\nKEY=" + valueToStringReflect(reflect.ValueOf(s)) + "\nNEXT=1")
			require.NoError(t, err)
			require.Equal(t, map[string]string{"ABC": "x", "KEY": s, "NEXT": "1"}, env)
		})
	}
}

func TestDefaultEnvNamedStringListIsOneValue(t *testing.T) {
	value := valueToStringReflect(reflect.ValueOf([]centrifuge.DeltaType{"fossil", "other"}))
	require.Equal(t, `"fossil other"`, value)
}

func TestDefaultEnvReferences(t *testing.T) {
	const ref = "${CENTRIFUGO_VAR_X}"
	// Replaced by godotenv when the variable is set in the file.
	require.Equal(t, `"`+ref+`"`, valueToStringReflect(reflect.ValueOf(ref)))
	require.Equal(t, `"a `+ref+`"`, valueToStringReflect(reflect.ValueOf([]string{"a", ref})))

	// Must reach Centrifugo as is, it replaces references in maps.
	headers := configtypes.MapStringString{"a": ref, "b": `q"\n&$ABC`}
	env, err := godotenv.Unmarshal("KEY=" + valueToStringReflect(reflect.ValueOf(headers)))
	require.NoError(t, err)
	var got map[string]string
	require.NoError(t, json.Unmarshal([]byte(env["KEY"]), &got))
	require.Equal(t, map[string]string(headers), got)
}

func TestCheckEnvValue(t *testing.T) {
	for _, v := range []any{"", "a", `a"b`, `a\b`, "`", "$", 1, true, []string{}, []string{`a"`, "b"}, configtypes.MapStringString{"a": `b"`}} {
		require.NoError(t, checkEnvValue("KEY", valueToStringReflect(reflect.ValueOf(v))), "%v", v)
	}
	for _, v := range []any{`topsecret"`, `topsecret\`, `"`, `\`, []string{"a", `topsecret"`}} {
		err := checkEnvValue("KEY", valueToStringReflect(reflect.ValueOf(v)))
		require.ErrorContains(t, err, "KEY", "%v", v)
		require.NotContains(t, err.Error(), "topsecret")
	}
}
