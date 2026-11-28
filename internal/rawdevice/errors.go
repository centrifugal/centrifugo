package rawdevice

import "errors"

var (
	errEmptyConnectionID = errors.New("envelope has empty connection_id")
	errEmptyPayload      = errors.New("envelope has empty payload")
	errMissingSuccess    = errors.New("envelope has no success field")
	errBrokerRequired    = errors.New("raw_device requires the engine broker to be exposed in app.Components")
	errConnectionClosed  = errors.New("connection is already closed")
)

// closeReason classifies why a raw device connection was closed. It is used
// for logs and for picking the WebSocket close code.
type closeReason string

const (
	closeReasonNormal              closeReason = "normal"
	closeReasonReadError           closeReason = "read_error"
	closeReasonWriteError          closeReason = "write_error"
	closeReasonBinaryFrame         closeReason = "binary_frame"
	closeReasonMessageTooBig       closeReason = "message_too_big"
	closeReasonAuthTimeout         closeReason = "auth_timeout"
	closeReasonIdleTimeout         closeReason = "idle_timeout"
	closeReasonWriteQueueFull      closeReason = "write_queue_full"
	closeReasonInvalidEnvelope     closeReason = "invalid_envelope"
	closeReasonShutdown            closeReason = "shutdown"
	closeReasonReplaced            closeReason = "replaced"
	closeReasonAuthFailed          closeReason = "auth_failed"
	closeReasonInvalidAuthResponse closeReason = "invalid_auth_response"
	closeReasonSubscriptionError   closeReason = "subscription_error"
	closeReasonMessageRateLimit    closeReason = "message_rate_limit"
	closeReasonPongTimeout         closeReason = "pong_timeout"
)
