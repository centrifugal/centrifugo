package websocket

import (
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

var (
	_ net.Conn = (*http2Stream)(nil)
)

// http2Stream is a wrapper for HTTP/2 extended CONNECT tunnel.
//
// Go's HTTP/2 server recycles the response writer once the handler returned,
// and using it after that panics. So the handler must call Close before it
// returns: Close waits for the calls in progress in other goroutines, and calls
// made after it return net.ErrClosed.
type http2Stream struct {
	io.ReadCloser
	io.Writer
	rc *http.ResponseController

	mu     sync.RWMutex // Held for reading while the response writer is used.
	closed bool

	deadlineMu sync.Mutex // Protects closing, held while the write deadline is set.
	closing    bool
}

// closeWriteWait bounds the writes in progress when the stream is closed.
const closeWriteWait = time.Second

// use calls fn, which uses the response writer, unless the stream is closed.
func (s *http2Stream) use(fn func() error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return net.ErrClosed
	}
	return fn()
}

func (s *http2Stream) Read(p []byte) (int, error) {
	return s.ReadCloser.Read(p)
}

func (s *http2Stream) Write(p []byte) (int, error) {
	var n int
	err := s.use(func() error {
		var err error
		n, err = s.Writer.Write(p)
		if err != nil {
			return err
		}
		return s.rc.Flush()
	})
	return n, err
}

func (s *http2Stream) Flush() error {
	return s.use(s.rc.Flush)
}

// Close ends reads, waits for writes in progress and makes the following ones
// fail. It sets a write deadline of its own, which can't be changed after that:
// a write in progress may have none, as another goroutine clears the deadline
// after its own write.
func (s *http2Stream) Close() error {
	err := s.ReadCloser.Close()
	_ = s.use(func() error {
		s.deadlineMu.Lock()
		defer s.deadlineMu.Unlock()
		if s.closing {
			return nil
		}
		s.closing = true
		return s.rc.SetWriteDeadline(time.Now().Add(closeWriteWait))
	})
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return err
}

// LocalAddr is not implemented for HTTP/2 streams.
// May be taken from request if needed.
func (s *http2Stream) LocalAddr() net.Addr {
	return &net.TCPAddr{}
}

// RemoteAddr is not implemented for HTTP/2 streams.
// May be taken from request if needed.
func (s *http2Stream) RemoteAddr() net.Addr {
	return &net.TCPAddr{}
}

// SetDeadline ...
func (s *http2Stream) SetDeadline(t time.Time) error {
	if err := s.SetWriteDeadline(t); err != nil {
		return err
	}
	return s.SetReadDeadline(t)
}

// SetReadDeadline ...
func (s *http2Stream) SetReadDeadline(t time.Time) error {
	return s.use(func() error { return s.rc.SetReadDeadline(t) })
}

// SetWriteDeadline ...
func (s *http2Stream) SetWriteDeadline(t time.Time) error {
	return s.use(func() error {
		s.deadlineMu.Lock()
		defer s.deadlineMu.Unlock()
		if s.closing {
			return net.ErrClosed
		}
		return s.rc.SetWriteDeadline(t)
	})
}
