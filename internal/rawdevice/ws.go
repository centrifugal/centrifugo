package rawdevice

import (
	"net/http"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"
)

const wsBufferSize = 4096

// Application close codes for raw device specific reasons (RFC 6455 private
// range 4000-4999).
const (
	closeCodeReplaced            = 4000
	closeCodeAuthFailed          = 4001
	closeCodeInvalidAuthResponse = 4002
)

func newUpgrader(checkOrigin func(*http.Request) bool) *websocket.Upgrader {
	return &websocket.Upgrader{
		ReadBufferSize:  wsBufferSize,
		WriteBufferSize: wsBufferSize,
		CheckOrigin:     checkOrigin,
	}
}

func closeCodeFor(reason closeReason) (int, string) {
	switch reason {
	case closeReasonNormal, closeReasonShutdown:
		return websocket.CloseNormalClosure, string(reason)
	case closeReasonReplaced:
		return closeCodeReplaced, string(reason)
	case closeReasonAuthFailed:
		return closeCodeAuthFailed, string(reason)
	case closeReasonInvalidAuthResponse:
		return closeCodeInvalidAuthResponse, string(reason)
	case closeReasonBinaryFrame:
		return websocket.CloseUnsupportedData, string(reason)
	case closeReasonMessageTooBig:
		return websocket.CloseMessageTooBig, string(reason)
	case closeReasonAuthTimeout, closeReasonIdleTimeout, closeReasonWriteQueueFull,
		closeReasonMessageRateLimit, closeReasonPongTimeout:
		return websocket.ClosePolicyViolation, string(reason)
	default:
		return websocket.CloseInternalServerErr, string(reason)
	}
}

// writeCloseFrame sends a best-effort close frame. Errors are ignored because
// the connection is already being torn down.
func writeCloseFrame(conn *websocket.Conn, reason closeReason, timeout time.Duration) {
	code, text := closeCodeFor(reason)
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(code, text),
		time.Now().Add(timeout),
	)
}

// frameTypeForMessageType maps an Envelope message_type to a WebSocket frame
// type. M1 only supports text frames.
func frameTypeForMessageType(messageType int) (int, bool) {
	if messageType == websocket.TextMessage {
		return websocket.TextMessage, true
	}
	return 0, false
}
