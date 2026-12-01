package rawdevice

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/app"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

const appConfigTemplate = `{
	"client": {"token": {"hmac_secret_key": "secret"}},
	"http_api": {"key": "api-key"},
	"usage_stats": {"disabled": true}
}`

const appConfigRawEnabled = `{
	"client": {"token": {"hmac_secret_key": "secret"}},
	"http_api": {"key": "api-key"},
	"usage_stats": {"disabled": true},
	"raw_device": {"enabled": true}
}`

func startTestApp(t *testing.T, configJSON string) *app.App {
	t.Helper()
	t.Setenv("CENTRIFUGO_HTTP_SERVER_PORT", "0")
	configPath := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(configJSON), 0600))
	opts := app.Options{Extensions: []app.Extension{New()}}
	a, err := app.New(app.Centrifugo(opts), configPath, opts)
	require.NoError(t, err)
	t.Cleanup(a.Close)
	require.NoError(t, a.Start())
	return a
}

func appHTTPAddr(t *testing.T, a *app.App) string {
	t.Helper()
	addrs := a.Addrs()
	require.NotEmpty(t, addrs)
	_, port, err := net.SplitHostPort(addrs[0].String())
	require.NoError(t, err)
	return "127.0.0.1:" + port
}

func TestAppRawDeviceDisabledByDefault(t *testing.T) {
	a := startTestApp(t, appConfigTemplate)
	addr := appHTTPAddr(t, a)

	resp, err := http.Get("http://" + addr + "/socket")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	// The native WebSocket endpoint must keep working with the extension loaded
	// but disabled.
	dialer := &websocket.Dialer{HandshakeTimeout: 2 * time.Second}
	conn, _, _, err := dialer.Dial("ws://"+addr+"/connection/websocket", nil)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestAppRawDeviceRouteConflict(t *testing.T) {
	const conflictingConfig = `{
		"client": {"token": {"hmac_secret_key": "secret"}},
		"http_api": {"key": "api-key"},
		"usage_stats": {"disabled": true},
		"websocket": {"handler_prefix": "/socket"},
		"raw_device": {"enabled": true, "path": "/socket"}
	}`

	t.Setenv("CENTRIFUGO_HTTP_SERVER_PORT", "0")
	configPath := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(conflictingConfig), 0600))
	opts := app.Options{Extensions: []app.Extension{New()}}
	a, err := app.New(app.Centrifugo(opts), configPath, opts)
	require.NoError(t, err)
	t.Cleanup(a.Close)

	// The raw device route is registered on the same external mux as the
	// native WebSocket handler, so sharing a path must fail startup instead of
	// silently overriding one of them.
	startErr := a.Start()
	require.Error(t, startErr)
	require.ErrorContains(t, startErr, `"/socket"`)
	require.ErrorContains(t, startErr, "already registered")
}

func TestAppRawDeviceRejectsNonPrivateAggregateChannel(t *testing.T) {
	const configJSON = `{
		"client": {"token": {"hmac_secret_key": "secret"}},
		"http_api": {"key": "api-key"},
		"usage_stats": {"disabled": true},
		"raw_device": {"enabled": true, "aggregate_channel": "device:events"}
	}`

	t.Setenv("CENTRIFUGO_HTTP_SERVER_PORT", "0")
	configPath := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(configJSON), 0600))
	opts := app.Options{Extensions: []app.Extension{New()}}
	// Extension setup runs while the App is built, so an invalid aggregate
	// channel must fail startup here instead of accepting the config.
	a, err := app.New(app.Centrifugo(opts), configPath, opts)
	require.Error(t, err)
	require.ErrorContains(t, err, "private_prefix")
	if a != nil {
		t.Cleanup(a.Close)
	}
}

func TestAppRawDeviceEnabled(t *testing.T) {
	a := startTestApp(t, appConfigRawEnabled)
	addr := appHTTPAddr(t, a)

	// The route is registered: a plain HTTP request reaches the WebSocket
	// upgrader and is rejected there instead of returning 404.
	resp, err := http.Get("http://" + addr + "/socket")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)

	// Replacing the node broker with the decorator must not break the native
	// WebSocket endpoint.
	dialer := &websocket.Dialer{HandshakeTimeout: 2 * time.Second}
	conn, _, _, err := dialer.Dial("ws://"+addr+"/connection/websocket", nil)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}
