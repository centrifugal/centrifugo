package rawdevice

import "sync"

// sessionState describes where a raw device connection is in its lifetime.
type sessionState int

const (
	// sessionStateConnected is the state right after the WebSocket upgrade,
	// before the device sends its authentication request.
	sessionStateConnected sessionState = iota
	// sessionStateAuthenticating means the first device message was published
	// to the auth channel and the connection waits for the backend response.
	sessionStateAuthenticating
	// sessionStateAuthenticated means the backend accepted the device and the
	// connection is bound to a trusted device id.
	sessionStateAuthenticated
	// sessionStateRejected means the backend rejected authentication; the
	// connection is closing and never becomes usable.
	sessionStateRejected
	// sessionStateClosed is terminal, set when the connection is torn down.
	sessionStateClosed
)

func (s sessionState) String() string {
	switch s {
	case sessionStateConnected:
		return "connected"
	case sessionStateAuthenticating:
		return "authenticating"
	case sessionStateAuthenticated:
		return "authenticated"
	case sessionStateRejected:
		return "rejected"
	default:
		return "closed"
	}
}

// session holds the per-connection state. It is a pointer exactly because it
// contains a mutex, and the connection and its cleanup path access it from
// different goroutines.
type session struct {
	mu           sync.Mutex
	state        sessionState
	connectionID string
	device       string
}

func newSession(connectionID string) *session {
	return &session{
		state:        sessionStateConnected,
		connectionID: connectionID,
	}
}

// markAuthenticating moves a freshly connected session to the authenticating
// state. It reports false if the connection already sent its first message or
// is no longer usable.
func (s *session) markAuthenticating() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionStateConnected {
		return false
	}
	s.state = sessionStateAuthenticating
	return true
}

// canAcceptAuthResponse reports whether an authentication response for the
// given connection id may still change the session state. Duplicate or late
// responses (after authentication, rejection, timeout or close) are refused.
func (s *session) canAcceptAuthResponse(connectionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == sessionStateAuthenticating && s.connectionID == connectionID
}

// completeAuth moves the session from authenticating to authenticated and
// binds the trusted device id. It reports false when the connection id does
// not match or the session is not authenticating anymore, which makes
// concurrent duplicate responses safe.
func (s *session) completeAuth(connectionID, deviceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionStateAuthenticating || s.connectionID != connectionID {
		return false
	}
	s.state = sessionStateAuthenticated
	s.device = deviceID
	return true
}

// rejectAuthentication moves an authenticating session to rejected. It
// reports false when the response is stale, mismatched or duplicated.
func (s *session) rejectAuthentication(connectionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionStateAuthenticating || s.connectionID != connectionID {
		return false
	}
	s.state = sessionStateRejected
	return true
}

// expireAuthentication is called by the auth timer. It only succeeds while the
// connection is still waiting for authentication, so a timer firing right
// after a successful login cannot close an authenticated connection.
func (s *session) expireAuthentication() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionStateConnected && s.state != sessionStateAuthenticating {
		return false
	}
	s.state = sessionStateClosed
	return true
}

func (s *session) markClosed() {
	s.mu.Lock()
	s.state = sessionStateClosed
	s.device = ""
	s.mu.Unlock()
}

func (s *session) stateValue() sessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *session) isAuthenticated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == sessionStateAuthenticated
}

// deviceID returns the trusted device id bound by a successful login, or an
// empty string if the connection is not authenticated.
func (s *session) deviceID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.device
}

func (s *session) matchesConnectionID(connectionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connectionID == connectionID
}
