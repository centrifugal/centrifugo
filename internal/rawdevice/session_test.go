package rawdevice

import (
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

func TestSessionAuthStateMachine(t *testing.T) {
	s := newSession("cid")
	require.Equal(t, sessionStateConnected, s.stateValue())
	require.True(t, s.matchesConnectionID("cid"))
	require.False(t, s.matchesConnectionID("other"))
	require.False(t, s.isAuthenticated())

	require.True(t, s.markAuthenticating())
	require.False(t, s.markAuthenticating())
	require.Equal(t, sessionStateAuthenticating, s.stateValue())
	require.True(t, s.canAcceptAuthResponse("cid"))
	require.False(t, s.canAcceptAuthResponse("other"))

	// A mismatched response must not change the session.
	require.False(t, s.completeAuth("other", "dev"))
	require.Equal(t, sessionStateAuthenticating, s.stateValue())
	require.Empty(t, s.deviceID())

	require.True(t, s.completeAuth("cid", "dev1"))
	require.True(t, s.isAuthenticated())
	require.Equal(t, "dev1", s.deviceID())
	require.False(t, s.canAcceptAuthResponse("cid"))
	// Duplicate success after authentication is refused.
	require.False(t, s.completeAuth("cid", "dev2"))
	require.Equal(t, "dev1", s.deviceID())
	// A failure response after authentication is refused too.
	require.False(t, s.rejectAuthentication("cid"))
	require.True(t, s.isAuthenticated())

	s.markClosed()
	require.Equal(t, sessionStateClosed, s.stateValue())
	require.False(t, s.isAuthenticated())
	require.Empty(t, s.deviceID())
	require.False(t, s.markAuthenticating())
}

func TestSessionRejectAndExpire(t *testing.T) {
	s := newSession("cid")
	require.True(t, s.markAuthenticating())
	require.True(t, s.rejectAuthentication("cid"))
	require.Equal(t, sessionStateRejected, s.stateValue())
	require.False(t, s.rejectAuthentication("cid"))
	require.False(t, s.expireAuthentication())
	require.False(t, s.completeAuth("cid", "dev"))

	// Timeout is allowed from CONNECTED, before the first device message.
	pending := newSession("cid2")
	require.True(t, pending.expireAuthentication())
	require.Equal(t, sessionStateClosed, pending.stateValue())
	require.False(t, pending.markAuthenticating())
	require.False(t, pending.expireAuthentication())

	// Timeout must not close an authenticated session.
	auth := newSession("cid3")
	require.True(t, auth.markAuthenticating())
	require.True(t, auth.completeAuth("cid3", "dev"))
	require.False(t, auth.expireAuthentication())
	require.True(t, auth.isAuthenticated())
}

func TestValidDeviceID(t *testing.T) {
	valid := []string{"394", "dev-1", "dev_1", "a.b", "A", "0", "abcDEF012._-"}
	for _, id := range valid {
		require.True(t, validDeviceID(id), "expected %q to be valid", id)
	}
	invalid := []string{"", "dev:1", "$device", "dev 1", "dev/1", "中文", "dev\x00", string(make([]byte, 129))}
	for _, id := range invalid {
		require.False(t, validDeviceID(id), "expected %q to be invalid", id)
	}
}

func TestCommandChannelDevice(t *testing.T) {
	cfg := testConfig()
	tests := []struct {
		channel string
		device  string
		ok      bool
	}{
		{"$device:dev1:cmd", "dev1", true},
		{"$device:394:cmd", "394", true},
		{"$device:dev1:event", "", false},
		{"$device::cmd", "", false},
		{"$device:dev:1:cmd", "", false},
		{"other:dev1:cmd", "", false},
		{"$device:dev1", "", false},
	}
	for _, tc := range tests {
		deviceID, ok := cfg.commandChannelDevice(tc.channel)
		require.Equal(t, tc.ok, ok, tc.channel)
		require.Equal(t, tc.device, deviceID, tc.channel)
	}
}

func TestDecodeAuthResponse(t *testing.T) {
	env, err := decodeAuthResponse([]byte(`{"connection_id":"cid","success":false}`))
	require.NoError(t, err)
	require.NotNil(t, env.Success)
	require.False(t, *env.Success)
	require.Empty(t, env.Payload)

	env, err = decodeAuthResponse([]byte(`{"connection_id":"cid","success":true,"device_id":"d","message_type":1,"payload":{"ok":true}}`))
	require.NoError(t, err)
	require.True(t, *env.Success)
	require.Equal(t, "d", env.DeviceID)
	require.Equal(t, `{"ok":true}`, string(env.Payload))

	for _, data := range []string{
		`{"connection_id":"cid"}`,
		`{"connection_id":"","success":true}`,
		`not json`,
		`{"connection_id":"cid","success":"yes","payload":{}}`,
	} {
		_, err := decodeAuthResponse([]byte(data))
		require.Error(t, err, data)
	}
}

func TestDecodeCommandEnvelope(t *testing.T) {
	env, err := decodeCommandEnvelope([]byte(`{"device_id":"d","message_type":1,"payload": {"a": 1} }`))
	require.NoError(t, err)
	require.Empty(t, env.ConnectionID)
	require.Equal(t, `{"a": 1}`, string(env.Payload))

	for _, data := range []string{
		`{"device_id":"d","message_type":1}`,
		`{"device_id":"d","payload":nope}`,
		`not json`,
	} {
		_, err := decodeCommandEnvelope([]byte(data))
		require.Error(t, err, data)
	}
}

func TestCloseCodesForM2Reasons(t *testing.T) {
	code, text := closeCodeFor(closeReasonReplaced)
	require.Equal(t, closeCodeReplaced, code)
	require.Equal(t, "replaced", text)
	code, text = closeCodeFor(closeReasonAuthFailed)
	require.Equal(t, closeCodeAuthFailed, code)
	require.Equal(t, "auth_failed", text)
	code, text = closeCodeFor(closeReasonInvalidAuthResponse)
	require.Equal(t, closeCodeInvalidAuthResponse, code)
	require.Equal(t, "invalid_auth_response", text)
}

func TestFrameTypeOnlyText(t *testing.T) {
	frameType, ok := frameTypeForMessageType(websocket.TextMessage)
	require.True(t, ok)
	require.Equal(t, websocket.TextMessage, frameType)
	_, ok = frameTypeForMessageType(websocket.BinaryMessage)
	require.False(t, ok)
}
