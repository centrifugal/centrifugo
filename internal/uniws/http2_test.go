package uniws

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/middleware"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/centrifugal/centrifuge"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const goDebugExtendedConnect = "http2xconnect=1"

// runWithExtendedConnect reports whether the test runs in a process with HTTP/2
// Extended CONNECT enabled. If not, it runs the test in a child process which
// has it: Go reads the setting once at start. A child process also turns a
// panic in a server goroutine into a failure of this test only.
func runWithExtendedConnect(t *testing.T) bool {
	t.Helper()
	goDebug := os.Getenv("GODEBUG")
	if strings.Contains(goDebug, goDebugExtendedConnect) {
		return true
	}
	if goDebug != "" {
		goDebug += ","
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "GODEBUG="+goDebug+goDebugExtendedConnect)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "--- PASS: "+t.Name())
	return false
}

// h2WebSocket is a WebSocket over an HTTP/2 stream (RFC 8441), as much of it as
// tests need: Go's HTTP client can't send Extended CONNECT requests.
type h2WebSocket struct {
	t      *testing.T
	framer *http2.Framer
	data   bytes.Buffer
}

func dialH2WebSocket(t *testing.T, server *httptest.Server, path string) *h2WebSocket {
	t.Helper()
	addr := server.Listener.Addr().String()
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.Equal(t, "h2", conn.ConnectionState().NegotiatedProtocol)
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))

	_, err = io.WriteString(conn, http2.ClientPreface)
	require.NoError(t, err)
	framer := http2.NewFramer(conn, conn)
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	require.NoError(t, framer.WriteSettings())

	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for _, h := range [][2]string{
		{":method", http.MethodConnect},
		{":protocol", "websocket"},
		{":scheme", "https"},
		{":authority", addr},
		{":path", path},
		{"sec-websocket-version", "13"},
	} {
		require.NoError(t, enc.WriteField(hpack.HeaderField{Name: h[0], Value: h[1]}))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true,
	}))

	c := &h2WebSocket{t: t, framer: framer}
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if headers, ok := frame.(*http2.MetaHeadersFrame); ok {
			require.Equal(t, "200", headers.PseudoValue("status"))
			require.False(t, headers.StreamEnded())
			return c
		}
	}
}

// fill reads from the stream until n bytes of its data are buffered.
func (c *h2WebSocket) fill(n int) {
	c.t.Helper()
	for c.data.Len() < n {
		frame, err := c.framer.ReadFrame()
		require.NoError(c.t, err)
		switch f := frame.(type) {
		case *http2.DataFrame:
			c.data.Write(f.Data())
			require.False(c.t, f.StreamEnded() && c.data.Len() < n, "stream ended by server")
		case *http2.RSTStreamFrame:
			require.Fail(c.t, "stream reset by server", f.ErrCode.String())
		}
	}
}

// read returns the next message which is not a ping.
func (c *h2WebSocket) read() (int, []byte) {
	c.t.Helper()
	for {
		c.fill(2)
		header := c.data.Next(2)
		messageType, size := int(header[0]&0x0f), int(header[1])
		if size == 126 {
			c.fill(2)
			size = int(binary.BigEndian.Uint16(c.data.Next(2)))
		}
		require.Less(c.t, size, 1<<16)
		c.fill(size)
		payload := bytes.Clone(c.data.Next(size))
		if messageType != websocket.PingMessage {
			return messageType, payload
		}
	}
}

// write sends a message, with a zero mask.
func (c *h2WebSocket) write(messageType int, payload []byte) {
	c.t.Helper()
	require.Less(c.t, len(payload), 126)
	frame := append([]byte{0x80 | byte(messageType), 0x80 | byte(len(payload)), 0, 0, 0, 0}, payload...)
	require.NoError(c.t, c.framer.WriteData(1, false, frame))
}

func TestUnidirectionalWebSocket_HTTP2(t *testing.T) {
	if !runWithExtendedConnect(t) {
		return
	}

	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = node.Shutdown(context.Background()) })
	node.OnConnecting(func(context.Context, centrifuge.ConnectEvent) (centrifuge.ConnectReply, error) {
		return centrifuge.ConnectReply{Credentials: &centrifuge.Credentials{UserID: "42"}}, nil
	})
	require.NoError(t, node.Run())

	handler := NewHandler(node, configtypes.UniWebSocket{}, nil, centrifuge.PingPongConfig{
		PingInterval: 50 * time.Millisecond, PongTimeout: 10 * time.Second,
	})
	server := httptest.NewUnstartedServer(middleware.LogRequest(handler))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	noClients := func() bool { return node.Hub().NumClients() == 0 }

	t.Run("connect in url, closed by server", func(t *testing.T) {
		conn := dialH2WebSocket(t, server, "/?cf_connect=%7B%7D")
		_, data := conn.read()
		ensureMessageHasClient(t, data)

		require.NoError(t, node.Disconnect("42", centrifuge.WithCustomDisconnect(centrifuge.DisconnectForceNoReconnect)))
		for {
			messageType, data := conn.read()
			if messageType != websocket.CloseMessage {
				continue // App-level pings and the disconnect push.
			}
			require.Equal(t, int(centrifuge.DisconnectForceNoReconnect.Code), int(binary.BigEndian.Uint16(data)))
			conn.write(websocket.CloseMessage, data)
			break
		}
		require.Eventually(t, noClients, 5*time.Second, 5*time.Millisecond)
	})

	t.Run("connect in message, closed by client", func(t *testing.T) {
		conn := dialH2WebSocket(t, server, "/")
		conn.write(websocket.TextMessage, []byte(`{}`))
		_, data := conn.read()
		ensureMessageHasClient(t, data)
		require.Equal(t, 1, node.Hub().NumClients())

		conn.write(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		require.Eventually(t, noClients, 5*time.Second, 5*time.Millisecond)
	})

	t.Run("stream reset by client", func(t *testing.T) {
		conn := dialH2WebSocket(t, server, "/?cf_connect=%7B%7D")
		_, data := conn.read()
		ensureMessageHasClient(t, data)

		require.NoError(t, conn.framer.WriteRSTStream(1, http2.ErrCodeCancel))
		require.Eventually(t, noClients, 5*time.Second, 5*time.Millisecond)
	})
}
