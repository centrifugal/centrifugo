package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeConfig(t *testing.T, name, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	return file
}

func TestEnvVarsInValues(t *testing.T) {
	t.Setenv("CENTRIFUGO_VAR_SECRET", "s3cret")
	t.Setenv("CENTRIFUGO_VAR_HOST", "redis")
	t.Setenv("CENTRIFUGO_VAR_NESTED", "${CENTRIFUGO_VAR_MISSING} $1 ${HOME}")
	t.Setenv("CENTRIFUGO_VAR_CERT", "/path/cert.pem")
	files := map[string]string{
		"config.json": `{
  "client": {"token": {"hmac_secret_key": "${CENTRIFUGO_VAR_SECRET}"}, "allowed_origins": ["https://a", "https://${CENTRIFUGO_VAR_HOST}"]},
  "admin": {"password": "a ${CENTRIFUGO_VAR_NESTED}"},
  "engine": {"redis": {"address": "redis://:${CENTRIFUGO_VAR_SECRET}@${CENTRIFUGO_VAR_HOST}:6379"}},
  "http_server": {"tls": {"cert_pem": "${CENTRIFUGO_VAR_CERT}"}},
  "proxies": [{"name": "p", "endpoint": "http://${CENTRIFUGO_VAR_HOST}/p", "http": {"static_headers": {"x": "${CENTRIFUGO_VAR_NESTED}"}}}]
}`,
		"config.yaml": `
client:
  token: {hmac_secret_key: "${CENTRIFUGO_VAR_SECRET}"}
  allowed_origins: ["https://a", "https://${CENTRIFUGO_VAR_HOST}"]
admin: {password: "a ${CENTRIFUGO_VAR_NESTED}"}
engine: {redis: {address: ["redis://:${CENTRIFUGO_VAR_SECRET}@${CENTRIFUGO_VAR_HOST}:6379"]}}
http_server: {tls: {cert_pem: "${CENTRIFUGO_VAR_CERT}"}}
proxies:
  - {name: p, endpoint: "http://${CENTRIFUGO_VAR_HOST}/p", http: {static_headers: [{key: x, value: "${CENTRIFUGO_VAR_NESTED}"}]}}
`,
		"config.toml": `
[client]
allowed_origins = ["https://a", "https://${CENTRIFUGO_VAR_HOST}"]
[client.token]
hmac_secret_key = "${CENTRIFUGO_VAR_SECRET}"
[admin]
password = "a ${CENTRIFUGO_VAR_NESTED}"
[engine.redis]
address = "redis://:${CENTRIFUGO_VAR_SECRET}@${CENTRIFUGO_VAR_HOST}:6379"
[http_server.tls]
cert_pem = "${CENTRIFUGO_VAR_CERT}"
[[proxies]]
name = "p"
endpoint = "http://${CENTRIFUGO_VAR_HOST}/p"
[proxies.http.static_headers]
x = "${CENTRIFUGO_VAR_NESTED}"
`,
	}
	for name, content := range files {
		t.Run(name, func(t *testing.T) {
			cfg, meta, err := GetConfig(nil, writeConfig(t, name, content))
			require.NoError(t, err)
			require.Equal(t, "s3cret", cfg.Client.Token.HMACSecretKey)
			require.Equal(t, []string{"https://a", "https://redis"}, cfg.Client.AllowedOrigins)
			require.Equal(t, []string{"redis://:s3cret@redis:6379"}, cfg.Engine.Redis.Address)
			require.EqualValues(t, "/path/cert.pem", cfg.HTTP.TLS.CertPem)
			require.Equal(t, "http://redis/p", cfg.Proxies[0].Endpoint)
			// What comes from a variable is not expanded again.
			require.Equal(t, "a ${CENTRIFUGO_VAR_MISSING} $1 ${HOME}", cfg.Admin.Password)
			require.EqualValues(t, map[string]string{"x": "${CENTRIFUGO_VAR_MISSING} $1 ${HOME}"}, cfg.Proxies[0].HTTP.StaticHeaders)
			require.Empty(t, meta.UnknownEnvs)
			require.Empty(t, meta.UnknownKeys)
			require.Empty(t, meta.Warnings)
		})
	}
}

// A direct variable of an option is more important than the file.
func TestEnvVarsInValuesAndDirectVariable(t *testing.T) {
	t.Setenv("CENTRIFUGO_VAR_SECRET", "from file")
	t.Setenv("CENTRIFUGO_ADMIN_PASSWORD", "${CENTRIFUGO_VAR_SECRET}")
	cfg, _, err := GetConfig(nil, writeConfig(t, "config.json", `{"admin":{"password":"${CENTRIFUGO_VAR_SECRET}"}}`))
	require.NoError(t, err)
	require.Equal(t, "${CENTRIFUGO_VAR_SECRET}", cfg.Admin.Password, "only values of the file are expanded")
}

// Variables the file refers to must be set even when the option is overridden.
func TestMissingEnvVarOfOverriddenOption(t *testing.T) {
	t.Setenv("CENTRIFUGO_ADMIN_PASSWORD", "direct")
	_, _, err := GetConfig(nil, writeConfig(t, "config.json", `{"admin":{"password":"${CENTRIFUGO_VAR_MISSING}"}}`))
	require.ErrorContains(t, err, `"CENTRIFUGO_VAR_MISSING" not found`)
}

func TestEnvVarsInValuesErrors(t *testing.T) {
	t.Setenv("CENTRIFUGO_VAR_EMPTY", "")
	t.Setenv("CENTRIFUGO_VAR_SECRET", "s3cret")
	for content, want := range map[string]string{
		`{"admin":{"password":"${CENTRIFUGO_VAR_MISSING}"}}`:                                        `"CENTRIFUGO_VAR_MISSING" not found`,
		`{"admin":{"password":"${CENTRIFUGO_VAR_EMPTY}"}}`:                                          `"CENTRIFUGO_VAR_EMPTY" is empty`,
		`{"proxies":[{"name":"p","endpoint":"${CENTRIFUGO_VAR_SECRET}${CENTRIFUGO_VAR_MISSING}"}]}`: `"CENTRIFUGO_VAR_MISSING" not found`,
		`{"admin":{"password":"${CENTRIFUGO_VAR_PW:-s3cret}"}}`:                                     `malformed reference to "CENTRIFUGO_VAR_PW"`,
		`{"admin":{"password":"${CENTRIFUGO_VAR_PW-s3cret}"}}`:                                      `malformed reference to "CENTRIFUGO_VAR_PW"`,
		// Not a string option: the error must not have the value.
		`{"client":{"ping_interval":"${CENTRIFUGO_VAR_SECRET}"}}`: "ping_interval",
		`{"client":{"channel_limit":"${CENTRIFUGO_VAR_SECRET}"}}`: "channel_limit",
		`{"client":{"insecure":"${CENTRIFUGO_VAR_SECRET}"}}`:      "insecure",
	} {
		_, _, err := GetConfig(nil, writeConfig(t, "config.json", content))
		require.ErrorContains(t, err, want, content)
		require.NotContains(t, err.Error(), "s3cret")
	}
}

func TestNotExpandedReferencesWarn(t *testing.T) {
	t.Setenv("CENTRIFUGO_VAR_OK", "ok")
	t.Setenv("OTHER", "other")
	cfg, meta, err := GetConfig(nil, writeConfig(t, "config.json", `{
  "admin": {"password": "${CENTRIFUGO_VR_PASSWORD}", "secret": "${CENTRIFUGO_VAR_OK}"},
  "http_api": {"key": "a${CENTRIFUGO_VAR_}"},
  "client": {"token": {"hmac_secret_key": "x$y{z}$1"}, "allowed_origins": ["${CENTRIFUGO_VAR_OK}", "${OTHER}"]}
}`))
	require.NoError(t, err)
	require.Equal(t, "${CENTRIFUGO_VR_PASSWORD}", cfg.Admin.Password)
	warnings := strings.Join(meta.Warnings, "\n")
	require.Len(t, meta.Warnings, 3, warnings)
	for _, option := range []string{`"admin.password"`, `"http_api.key"`, `"client.allowed_origins.[1]"`} {
		require.Contains(t, warnings, option)
	}
	require.NotContains(t, warnings, "VR_PASSWORD")
}

func TestMistypedReferencesWarn(t *testing.T) {
	for _, value := range []string{"${CENTRIFUGO_VAR_S", "$CENTRIFUGO_VAR_S", "$(CENTRIFUGO_VAR_S)", "${ CENTRIFUGO_VAR_S }", "${CENTRIFUGO-VAR_S}", "${centrifugo_var_s}"} {
		_, meta, err := GetConfig(nil, writeConfig(t, "config.json", `{"admin":{"password":"`+value+`"}}`))
		require.NoError(t, err)
		require.Len(t, meta.Warnings, 1, value)
	}
}

func TestGetBaseConfigKeepsReferences(t *testing.T) {
	t.Setenv("CENTRIFUGO_VAR_SECRET", "s3cret")
	cfg, _, err := GetBaseConfig(writeConfig(t, "config.json", `{
  "admin": {"password": "${CENTRIFUGO_VAR_SECRET}", "secret": "${CENTRIFUGO_VAR_MISSING}"},
  "proxies": [
    {"name": "a", "http": {"static_headers": {"x": "Bearer ${CENTRIFUGO_VAR_SECRET}"}}},
    {"name": "b", "http": {"static_headers": [{"key": "x", "value": "${CENTRIFUGO_VAR_MISSING}"}]}}
  ]
}`))
	require.NoError(t, err)
	require.Equal(t, "${CENTRIFUGO_VAR_SECRET}", cfg.Admin.Password)
	require.Equal(t, "${CENTRIFUGO_VAR_MISSING}", cfg.Admin.Secret)
	require.EqualValues(t, map[string]string{"x": "Bearer ${CENTRIFUGO_VAR_SECRET}"}, cfg.Proxies[0].HTTP.StaticHeaders)
	require.EqualValues(t, map[string]string{"x": "${CENTRIFUGO_VAR_MISSING}"}, cfg.Proxies[1].HTTP.StaticHeaders)
}

func TestReferencesInDirectVariablesWarn(t *testing.T) {
	t.Setenv("CENTRIFUGO_VAR_SECRET", "s3cret")
	t.Setenv("CENTRIFUGO_ADMIN_PASSWORD", "${CENTRIFUGO_VAR_SECRET}")
	t.Setenv("CENTRIFUGO_HTTP_API_KEY", "$(CENTRIFUGO_VAR_SECRET)")
	t.Setenv("CENTRIFUGO_ADMIN_SECRET", "a$b{c}$1")
	t.Setenv("CENTRIFUGO_PROXIES_P_HTTP_STATIC_HEADERS", `{"x":"${CENTRIFUGO_VAR_SECRET}"}`)
	t.Setenv("CENTRIFUGO_PROXIES_Q_HTTP_STATIC_HEADERS", `{"x":"${CENTRIFUGO_VR_SECRET}"}`)
	cfg, meta, err := GetConfig(nil, writeConfig(t, "config.json", `{"proxies":[{"name":"p"},{"name":"q"}]}`))
	require.NoError(t, err)
	require.EqualValues(t, map[string]string{"x": "s3cret"}, cfg.Proxies[0].HTTP.StaticHeaders)
	require.Len(t, meta.Warnings, 3)
	require.Contains(t, meta.Warnings[0], `"CENTRIFUGO_ADMIN_PASSWORD"`)
	require.Contains(t, meta.Warnings[1], `"CENTRIFUGO_HTTP_API_KEY"`)
	require.Contains(t, meta.Warnings[2], `"CENTRIFUGO_PROXIES_Q_HTTP_STATIC_HEADERS"`)
}
