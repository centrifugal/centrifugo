package unihttpstream

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/middleware"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/protocol"
	"github.com/stretchr/testify/require"
)

func ensureHTTPStreamMessageHasClient(t *testing.T, data string) {
	t.Log(data)
	var reply protocol.Reply
	err := json.Unmarshal([]byte(data), &reply)
	require.NoError(t, err)
	require.NotEmpty(t, reply.Connect.Client)
}

func readHTTPStreamMessage(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func TestUnidirectionalHTTPStream(t *testing.T) {
	t.Parallel()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = node.Shutdown(context.Background()) })

	node.OnConnecting(func(ctx context.Context, event centrifuge.ConnectEvent) (centrifuge.ConnectReply, error) {
		return centrifuge.ConnectReply{
			Credentials: &centrifuge.Credentials{},
		}, nil
	})

	config := configtypes.UniHTTPStream{
		MaxRequestBodySize: 65536,
	}

	pingPong := centrifuge.PingPongConfig{
		PingInterval: time.Second,
		PongTimeout:  1 * time.Second,
	}

	handler := NewHandler(node, config, pingPong)

	server := httptest.NewServer(middleware.LogRequest(handler))
	t.Cleanup(func() { server.Close() })

	t.Run("truncated POST body", func(t *testing.T) {
		for _, size := range []int{1, config.MaxRequestBodySize} {
			body := io.MultiReader(strings.NewReader(strings.Repeat(" ", size)), iotest.ErrReader(io.ErrUnexpectedEOF))
			req := httptest.NewRequest(http.MethodPost, "/", body)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, "read %d bytes before unexpected EOF", size)
		}
	})

	t.Run("successful connection with POST body", func(t *testing.T) {
		connectReq := `{}`
		resp, err := http.Post(server.URL, "application/json", strings.NewReader(connectReq))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"))

		reader := bufio.NewReader(resp.Body)
		message, err := readHTTPStreamMessage(reader)
		require.NoError(t, err)
		ensureHTTPStreamMessageHasClient(t, message)
	})

	t.Run("null connect request in POST body", func(t *testing.T) {
		// null is an empty connect request; it must never reach the
		// connect handler as a nil request.
		resp, err := http.Post(server.URL, "application/json", strings.NewReader("null"))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusOK, resp.StatusCode)
		message, err := readHTTPStreamMessage(bufio.NewReader(resp.Body))
		require.NoError(t, err)
		ensureHTTPStreamMessageHasClient(t, message)
	})

	t.Run("invalid connect request in POST body", func(t *testing.T) {
		resp, err := http.Post(server.URL, "application/json", strings.NewReader("invalid-json"))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("empty POST body", func(t *testing.T) {
		resp, err := http.Post(server.URL, "application/json", strings.NewReader(""))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})

	t.Run("GET method not allowed", func(t *testing.T) {
		resp, err := http.Get(server.URL)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	})

	t.Run("PUT method not allowed", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPut, server.URL, strings.NewReader("{}"))
		require.NoError(t, err)

		client := &http.Client{}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)
	})

	t.Run("OPTIONS method", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodOptions, server.URL, nil)
		require.NoError(t, err)

		client := &http.Client{}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusNoContent, resp.StatusCode)
		require.Equal(t, "300", resp.Header.Get("Access-Control-Max-Age"))
		require.Equal(t, "POST, OPTIONS", resp.Header.Get("Access-Control-Allow-Methods"))
	})

	t.Run("large request body", func(t *testing.T) {
		// Create a request body larger than typical limits
		largeBody := strings.Repeat("a", 100000)
		connectReq := `{"data":"` + largeBody + `"}`

		resp, err := http.Post(server.URL, "application/json", strings.NewReader(connectReq))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
	})

	t.Run("ping cycle", func(t *testing.T) {
		t.Parallel()
		resp, err := http.Post(server.URL, "application/json", strings.NewReader("{}"))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusOK, resp.StatusCode)

		reader := bufio.NewReader(resp.Body)

		// Read connect response
		message, err := readHTTPStreamMessage(reader)
		require.NoError(t, err)
		ensureHTTPStreamMessageHasClient(t, message)

		for {
			message, err = readHTTPStreamMessage(reader)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(message) == "{}" {
				t.Logf("centrifugal protocol ping received: %s", message)
				return
			}
		}
	})

	t.Run("malformed JSON in body", func(t *testing.T) {
		malformedJSON := `{"incomplete": json`
		resp, err := http.Post(server.URL, "application/json", strings.NewReader(malformedJSON))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()

		require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	})
}

func TestUnidirectionalHTTPStreamNonPositiveMaxRequestBodySize(t *testing.T) {
	t.Parallel()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = node.Shutdown(context.Background()) })

	for _, size := range []int{-1, 0} {
		handler := NewHandler(node, configtypes.UniHTTPStream{MaxRequestBodySize: size}, centrifuge.PingPongConfig{})

		// A small body is read and parsed, so invalid JSON gives 400, not 413.
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("invalid-json"))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code, "max_request_body_size %d", size)

		// The default limit (65536 bytes) still applies.
		req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat(" ", 65537)))
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "max_request_body_size %d", size)
	}
}
