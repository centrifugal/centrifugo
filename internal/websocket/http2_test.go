package websocket

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Go's HTTP/2 server recycles the response writer once the handler returned:
// using it panics. A goroutine of a transport, such as a frame ping which
// already started, may still use the connection at that point.
func TestHTTP2StreamUseAfterHandlerReturned(t *testing.T) {
	var stream *http2Stream
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream = &http2Stream{ReadCloser: r.Body, Writer: w, rc: http.NewResponseController(w)}
		_, err := stream.Write([]byte("hello"))
		require.NoError(t, err)
		require.NoError(t, stream.Close())
		require.NoError(t, stream.Close())
	}))
	server.EnableHTTP2 = true
	server.StartTLS()

	resp, err := server.Client().Post(server.URL, "text/plain", nil)
	require.NoError(t, err)
	require.Equal(t, 2, resp.ProtoMajor)
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "hello", string(data))
	_ = resp.Body.Close()
	server.Close() // Waits for the handler to be done.

	deadline := time.Now().Add(time.Second)
	for name, use := range map[string]func() error{
		"Write":            func() error { _, err := stream.Write([]byte("x")); return err },
		"Flush":            stream.Flush,
		"SetDeadline":      func() error { return stream.SetDeadline(deadline) },
		"SetReadDeadline":  func() error { return stream.SetReadDeadline(deadline) },
		"SetWriteDeadline": func() error { return stream.SetWriteDeadline(deadline) },
	} {
		t.Run(name, func(t *testing.T) {
			require.NotPanics(t, func() { require.ErrorIs(t, use(), net.ErrClosed) })
		})
	}
}

type blockingResponseWriter struct {
	http.ResponseWriter
	started chan struct{}
	release chan struct{}
}

func (w *blockingResponseWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.release
	return len(p), nil
}

// A handler closes the stream before it returns, so Close must not return while
// another goroutine still uses the response writer.
func TestHTTP2StreamCloseWaitsForWrite(t *testing.T) {
	w := &blockingResponseWriter{
		ResponseWriter: httptest.NewRecorder(),
		started:        make(chan struct{}),
		release:        make(chan struct{}),
	}
	stream := &http2Stream{ReadCloser: http.NoBody, Writer: w, rc: http.NewResponseController(w)}

	var wg sync.WaitGroup
	wg.Go(func() { _, _ = stream.Write([]byte("x")) })
	<-w.started

	closed := make(chan struct{})
	wg.Go(func() {
		_ = stream.Close()
		close(closed)
	})
	require.Never(t, func() bool {
		select {
		case <-closed:
			return true
		default:
			return false
		}
	}, 50*time.Millisecond, 5*time.Millisecond)

	close(w.release)
	wg.Wait()
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The write deadline of a frame may be cleared by another goroutine which just
// finished its own write. Close must not wait for such a frame until a client
// which does not read goes away.
func TestHTTP2StreamCloseBoundsWriteWithoutDeadline(t *testing.T) {
	closed := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.Flush()
		started := make(chan struct{})
		stream := &http2Stream{ReadCloser: r.Body, rc: rc, Writer: writerFunc(func(p []byte) (int, error) {
			close(started)
			return w.Write(p)
		})}
		writeErr := make(chan error, 1)
		go func() {
			// More than the client accepts without reading the response.
			_, err := stream.Write(make([]byte, 32<<20))
			writeErr <- err
		}()
		<-started
		_ = stream.Close()
		if <-writeErr != nil {
			close(closed)
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	defer server.CloseClientConnections()

	resp, err := server.Client().Get(server.URL)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 2, resp.ProtoMajor)

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		require.Fail(t, "Close waits for a write without a deadline")
	}
}
