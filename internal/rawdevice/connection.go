package rawdevice

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/rs/zerolog/log"
)

const closeWaitExtra = time.Second

// connection is a single accepted raw device WebSocket connection.
//
// Concurrency: the handler goroutine runs the read loop, a dedicated writer
// goroutine is the only one writing data frames, and timers call close. close
// only signals a close channel; the writer sends the close frame and closes
// the underlying WebSocket to unblock the reader.
type connection struct {
	id         string
	cfg        Config
	ws         *websocket.Conn
	remoteAddr string
	mgr        *manager
	publisher  publisher
	subscriber subscriber
	session    *session

	writeCh    chan []byte
	closeCh    chan struct{}
	gracefulCh chan struct{}
	writerDone chan struct{}
	done       chan struct{}

	closeOnce sync.Once
	reasonMu  sync.Mutex
	reason    closeReason

	msgLimiter *tokenBucket

	timerMu   sync.Mutex
	authTimer *time.Timer
	idleTimer *time.Timer
	pongTimer *time.Timer

	// authMu serializes the command subscription setup of a successful login
	// with teardown, so a connection closed concurrently cannot leak a broker
	// subscription. cmdChannel/cmdSubscribed are guarded by it.
	authMu        sync.Mutex
	cmdChannel    string
	cmdSubscribed bool
	cleaned       bool

	// authMarked and removed are guarded by manager.mu.
	authMarked bool
	removed    bool
}

func newConnection(id string, ws *websocket.Conn, cfg Config, mgr *manager, pub publisher, sub subscriber) *connection {
	return &connection{
		id:         id,
		cfg:        cfg,
		ws:         ws,
		remoteAddr: ws.RemoteAddr().String(),
		mgr:        mgr,
		publisher:  pub,
		subscriber: sub,
		session:    newSession(id),
		writeCh:    make(chan []byte, cfg.WriteQueueSize),
		closeCh:    make(chan struct{}),
		gracefulCh: make(chan struct{}),
		writerDone: make(chan struct{}),
		done:       make(chan struct{}),
		reason:     closeReasonNormal,
		msgLimiter: newTokenBucket(cfg.MaxUpstreamMessagesPerSecond, cfg.MaxUpstreamMessageBurst, time.Now()),
	}
}

// run blocks until the connection is closed and then cleans it up.
func (c *connection) run() {
	defer c.cleanup()
	go c.writeLoop()
	c.startTimers()
	c.ws.SetReadLimit(int64(c.cfg.MaxMessageSize))
	if c.cfg.PingInterval > 0 {
		// The pong handler runs inside the reader goroutine. It only touches
		// timers and the connection deadline, never the write queue.
		c.ws.SetPongHandler(func([]byte) error {
			c.handlePong()
			return nil
		})
	}
	log.Debug().Str("connection_id", c.id).Str("remote_addr", c.remoteAddr).Msg("raw device connection established")
	for {
		_ = c.ws.SetReadDeadline(time.Now().Add(c.effectiveReadDeadline()))
		messageType, data, err := c.ws.ReadMessage()
		if err != nil {
			c.close(readCloseReason(err))
			return
		}
		c.touchIdle()
		if !c.handleFrame(messageType, data) {
			return
		}
	}
}

func readCloseReason(err error) closeReason {
	if errors.Is(err, websocket.ErrReadLimit) {
		return closeReasonMessageTooBig
	}
	return closeReasonReadError
}

// handleFrame returns false when the read loop must stop.
func (c *connection) handleFrame(messageType int, data []byte) bool {
	log.Debug().
		Str("connection_id", c.id).
		Str("remote_addr", c.remoteAddr).
		Int("message_type", messageType).
		Int("message_size", len(data)).
		Str("session_state", c.session.stateValue().String()).
		Msg("raw device message received")

	switch messageType {
	case websocket.TextMessage:
	case websocket.BinaryMessage:
		c.close(closeReasonBinaryFrame)
		return false
	default:
		return true
	}
	if len(data) > c.cfg.MaxMessageSize {
		c.close(closeReasonMessageTooBig)
		return false
	}
	if !c.msgLimiter.Allow(time.Now()) {
		// Authentication requests and authenticated upstream messages share one
		// bounded per-connection bucket.
		metricsDropped("message_rate_limit")
		log.Warn().Str("connection_id", c.id).Str("device_id", c.session.deviceID()).
			Str("reason", string(closeReasonMessageRateLimit)).Msg("raw device upstream message rate limit exceeded")
		c.close(closeReasonMessageRateLimit)
		return false
	}
	switch c.session.stateValue() {
	case sessionStateConnected:
		return c.handleFirstMessage(data)
	case sessionStateAuthenticating:
		// Messages sent while the login is in flight are dropped and counted.
		c.mgr.counters.droppedMessages.Add(1)
		return true
	case sessionStateAuthenticated:
		return c.handleAuthenticatedMessage(data)
	default:
		// REJECTED and CLOSED connections never read business messages again.
		return false
	}
}

// handleFirstMessage publishes the first device message as the authentication
// request. The device payload is not inspected beyond JSON validity.
func (c *connection) handleFirstMessage(data []byte) bool {
	if !json.Valid(data) {
		c.close(closeReasonInvalidEnvelope)
		return false
	}
	if !c.session.markAuthenticating() {
		return true
	}
	envelope := encodeUpstream("", c.id, "", websocket.TextMessage, data)
	if _, err := c.publisher.Publish(c.cfg.AuthChannel, envelope); err != nil {
		log.Warn().
			Err(err).
			Str("connection_id", c.id).
			Str("channel", c.cfg.AuthChannel).
			Msg("error publishing raw device auth request")
		c.mgr.counters.publishErrors.Add(1)
	} else {
		log.Debug().
			Str("connection_id", c.id).
			Str("channel", c.cfg.AuthChannel).
			Msg("raw device auth request published")
		metricsMessage("upstream")
	}
	return true
}

// handleAuthenticatedMessage publishes a device business message to the
// event channel of the trusted device id.
func (c *connection) handleAuthenticatedMessage(data []byte) bool {
	deviceID := c.session.deviceID()
	if deviceID == "" {
		return false
	}
	if !json.Valid(data) {
		c.close(closeReasonInvalidEnvelope)
		return false
	}
	eventID, err := newEventID()
	if err != nil {
		log.Error().Err(err).Str("connection_id", c.id).Str("device_id", deviceID).Msg("error generating raw device event id")
		c.mgr.counters.publishErrors.Add(1)
		return true
	}
	envelope := encodeUpstream(eventID, c.id, deviceID, websocket.TextMessage, data)
	eventChannel := c.cfg.eventChannel(deviceID)
	if _, err := c.publisher.Publish(eventChannel, envelope); err != nil {
		log.Warn().Err(err).Str("connection_id", c.id).Str("device_id", deviceID).
			Str("event_id", eventID).Str("channel", eventChannel).Msg("error publishing raw device event")
		c.mgr.counters.publishErrors.Add(1)
	} else {
		c.mgr.counters.upstreamPublished.Add(1)
		metricsMessage("upstream")
	}
	if c.cfg.AggregateChannel != "" {
		if _, err := c.publisher.Publish(c.cfg.AggregateChannel, envelope); err != nil {
			log.Warn().Err(err).Str("connection_id", c.id).Str("device_id", deviceID).
				Str("event_id", eventID).Str("channel", c.cfg.AggregateChannel).Msg("error publishing raw device aggregate event")
			c.mgr.counters.aggregatePublishErrors.Add(1)
			metricsAggregatePublish("error")
		} else {
			c.mgr.counters.aggregatePublished.Add(1)
			metricsAggregatePublish("success")
		}
	}
	return true
}

// handleAuthResponse applies a validated authentication response. Only a
// session that is still authenticating and whose connection id matches can be
// changed; everything else is dropped and counted.
func (c *connection) handleAuthResponse(env Envelope) {
	if env.Success == nil {
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		return
	}
	payload := []byte(env.Payload)
	if !*env.Success {
		if !c.session.rejectAuthentication(env.ConnectionID) {
			c.mgr.counters.invalidAuthResponses.Add(1)
			metricsAuthResult("invalid")
			return
		}
		c.mgr.counters.authFailure.Add(1)
		metricsAuthResult("failure")
		log.Info().Str("connection_id", c.id).Str("reason", string(closeReasonAuthFailed)).
			Msg("raw device authentication rejected by backend")
		c.writeAuthPayload(env, payload)
		// The queued payload must be flushed before the close frame so the
		// device receives the failure reason.
		c.closeAfterWrite(closeReasonAuthFailed)
		return
	}

	deviceID := env.DeviceID
	if len(payload) == 0 {
		// A success response without payload cannot be written back; treat it
		// as malformed and let the auth timeout close the connection.
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		return
	}
	if !validDeviceID(deviceID) {
		if !c.session.rejectAuthentication(env.ConnectionID) {
			c.mgr.counters.invalidAuthResponses.Add(1)
			metricsAuthResult("invalid")
			return
		}
		c.mgr.counters.authFailure.Add(1)
		metricsAuthResult("failure")
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		log.Warn().Str("connection_id", c.id).Str("reason", string(closeReasonInvalidAuthResponse)).
			Msg("raw device authentication response has an invalid device id")
		c.writeAuthPayload(env, payload)
		c.closeAfterWrite(closeReasonInvalidAuthResponse)
		return
	}
	if _, ok := frameTypeForMessageType(env.MessageType); !ok {
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		return
	}
	if len(payload) > c.cfg.MaxMessageSize {
		if c.session.rejectAuthentication(env.ConnectionID) {
			c.mgr.counters.authFailure.Add(1)
			metricsAuthResult("failure")
			c.close(closeReasonMessageTooBig)
		}
		return
	}

	// Claim the authentication transition before touching the broker so a
	// duplicate response arriving concurrently cannot subscribe twice.
	if !c.session.completeAuth(env.ConnectionID, deviceID) {
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		return
	}

	cmdChannel := c.cfg.commandChannel(deviceID)
	if err := c.subscribeCommandChannel(cmdChannel); err != nil {
		log.Error().Err(err).Str("connection_id", c.id).Str("device_id", deviceID).
			Str("channel", cmdChannel).Msg("error subscribing raw device command channel")
		c.mgr.counters.subscribeErrors.Add(1)
		c.close(closeReasonSubscriptionError)
		return
	}

	old, bound := c.mgr.bindDevice(deviceID, c)
	if !bound {
		// The connection was removed while subscribing; release the
		// subscription instead of leaking it.
		c.releaseCommandSubscription()
		return
	}
	c.stopAuthTimer()
	c.mgr.markAuthenticated(c)
	c.mgr.counters.authSuccess.Add(1)
	metricsAuthResult("success")
	if old != nil && old != c {
		c.mgr.counters.replaced.Add(1)
		log.Info().Str("connection_id", c.id).Str("device_id", deviceID).
			Str("replaced_connection_id", old.id).Str("reason", string(closeReasonReplaced)).
			Msg("raw device connection replaced an older connection")
		old.close(closeReasonReplaced)
	}
	log.Debug().Str("connection_id", c.id).Str("device_id", deviceID).Msg("raw device authenticated")
	c.enqueue(payload)
}

// subscribeCommandChannel subscribes to the device command channel unless the
// connection was already torn down. It guards against a teardown racing with
// a late authentication response.
func (c *connection) subscribeCommandChannel(channel string) error {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	if c.cleaned {
		return errConnectionClosed
	}
	if err := c.subscriber.Subscribe(channel); err != nil {
		return err
	}
	c.cmdChannel = channel
	c.cmdSubscribed = true
	metricsCommandSubscriptionOpened()
	return nil
}

// releaseCommandSubscription unsubscribes the command channel if this
// connection subscribed one. It also marks the connection as cleaned so no
// later authentication response may subscribe again.
func (c *connection) releaseCommandSubscription() {
	c.authMu.Lock()
	channel := c.cmdChannel
	subscribed := c.cmdSubscribed
	c.cmdChannel = ""
	c.cmdSubscribed = false
	c.cleaned = true
	c.authMu.Unlock()
	if !subscribed || channel == "" {
		return
	}
	// Unsubscription may run after the node broker was closed during shutdown;
	// errors are expected there and only logged.
	if err := c.subscriber.Unsubscribe(channel); err != nil {
		log.Debug().Err(err).Str("connection_id", c.id).Str("channel", channel).
			Msg("error unsubscribing raw device command channel")
	}
	metricsCommandSubscriptionClosed()
}

// writeAuthPayload queues an authentication response payload to be written
// back to the device. Unsupported message types and oversized payloads are
// dropped and counted rather than written.
func (c *connection) writeAuthPayload(env Envelope, payload []byte) {
	if len(payload) == 0 {
		return
	}
	if _, ok := frameTypeForMessageType(env.MessageType); !ok {
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		return
	}
	if len(payload) > c.cfg.MaxMessageSize {
		c.mgr.counters.invalidAuthResponses.Add(1)
		metricsAuthResult("invalid")
		return
	}
	c.enqueue(payload)
}

// deliverCommand queues a command payload for the active device connection.
// The manager validates the envelope before calling it.
func (c *connection) deliverCommand(env Envelope) bool {
	return c.enqueue([]byte(env.Payload))
}

// enqueue hands a payload to the writer without blocking. It reports false if
// the connection is closing or the bounded queue is full.
func (c *connection) enqueue(payload []byte) bool {
	select {
	case <-c.closeCh:
		return false
	case <-c.gracefulCh:
		return false
	default:
	}
	select {
	case c.writeCh <- payload:
		return true
	default:
		metricsSlowConsumerClosed()
		metricsDropped("write_queue_full")
		log.Warn().Str("connection_id", c.id).Str("device_id", c.session.deviceID()).
			Str("reason", string(closeReasonWriteQueueFull)).Msg("raw device write queue is full, closing slow consumer")
		c.close(closeReasonWriteQueueFull)
		return false
	}
}

func (c *connection) writeLoop() {
	defer close(c.writerDone)
	var pingC <-chan time.Time
	if c.cfg.PingInterval > 0 {
		ticker := time.NewTicker(c.cfg.PingInterval)
		defer ticker.Stop()
		pingC = ticker.C
	}
	for {
		select {
		case <-c.closeCh:
			c.finishWriter()
			return
		case <-c.gracefulCh:
			// Flush everything already queued (for example an authentication
			// failure payload) before sending the close frame.
			c.drainAndFinish()
			return
		case <-pingC:
			if !c.sendPing() {
				return
			}
		case payload := <-c.writeCh:
			if !c.writePayload(payload) {
				return
			}
		}
	}
}

// sendPing writes a control ping and arms the pong deadline. WriteControl is
// safe to call from the writer goroutine and does not touch the data queue.
func (c *connection) sendPing() bool {
	deadline := time.Now().Add(c.cfg.WriteTimeout)
	if err := c.ws.WriteControl(websocket.PingMessage, nil, deadline); err != nil {
		c.close(closeReasonWriteError)
		_ = c.ws.Close()
		return false
	}
	c.armPongTimer()
	return true
}

func (c *connection) armPongTimer() {
	c.timerMu.Lock()
	if c.pongTimer != nil {
		// A pong is already outstanding. Do not extend its deadline on every
		// ping, otherwise a silent peer could avoid the timeout forever.
		c.timerMu.Unlock()
		return
	}
	c.pongTimer = time.AfterFunc(c.cfg.PongTimeout, func() {
		metricsDropped("pong_timeout")
		log.Warn().Str("connection_id", c.id).Str("device_id", c.session.deviceID()).
			Str("reason", string(closeReasonPongTimeout)).Msg("raw device pong timeout")
		c.close(closeReasonPongTimeout)
	})
	c.timerMu.Unlock()
}

// effectiveReadDeadline returns a duration suitable for SetReadDeadline on
// the underlying WebSocket. It ensures the IdleTimeout timer gets a chance to
// fire first instead of being trumped by a shorter ReadTimeout.
//
// When PingInterval is enabled, the deadline covers one full ping cycle so the
// pong handler can reset it. When ping is disabled, the deadline is at least
// IdleTimeout + grace — any read failure (e.g. the peer died mid-idle) still
// breaks the read loop, but a merely silent idle connection falls through to
// the IdleTimeout timer as intended. ReadTimeout is always respected if it is
// larger than the computed floor.
func (c *connection) effectiveReadDeadline() time.Duration {
	const grace = 10 * time.Second
	if c.cfg.PingInterval > 0 {
		pingBased := c.cfg.PingInterval + c.cfg.PongTimeout + 5*time.Second
		if pingBased > c.cfg.ReadTimeout {
			return pingBased
		}
		return c.cfg.ReadTimeout
	}
	idleBased := c.cfg.IdleTimeout + grace
	if idleBased > c.cfg.ReadTimeout {
		return idleBased
	}
	return c.cfg.ReadTimeout
}

// handlePong runs in the reader goroutine when a pong frame arrives. It clears
// the pending pong deadline and extends both the read deadline and the idle
// timer so a responsive peer is not closed by read/idle timeouts.
func (c *connection) handlePong() {
	c.timerMu.Lock()
	if c.pongTimer != nil {
		c.pongTimer.Stop()
		c.pongTimer = nil
	}
	c.timerMu.Unlock()
	_ = c.ws.SetReadDeadline(time.Now().Add(c.effectiveReadDeadline()))
	c.touchIdle()
}

func (c *connection) writePayload(payload []byte) bool {
	_ = c.ws.SetWriteDeadline(time.Now().Add(c.cfg.WriteTimeout))
	if err := c.ws.WriteMessage(websocket.TextMessage, payload); err != nil {
		c.close(closeReasonWriteError)
		_ = c.ws.Close()
		return false
	}
	metricsMessage("downstream")
	c.touchIdle()
	return true
}

func (c *connection) drainAndFinish() {
	for {
		select {
		case payload := <-c.writeCh:
			if !c.writePayload(payload) {
				return
			}
		default:
			c.finishWriter()
			return
		}
	}
}

func (c *connection) finishWriter() {
	writeCloseFrame(c.ws, c.closeReason(), c.cfg.WriteTimeout)
	_ = c.ws.Close()
}

func (c *connection) startTimers() {
	c.timerMu.Lock()
	defer c.timerMu.Unlock()
	c.authTimer = time.AfterFunc(c.cfg.AuthTimeout, func() {
		if c.session.expireAuthentication() {
			c.mgr.counters.authTimeouts.Add(1)
			metricsAuthResult("timeout")
			log.Warn().Str("connection_id", c.id).Str("reason", string(closeReasonAuthTimeout)).
				Msg("raw device authentication timed out")
			c.close(closeReasonAuthTimeout)
		}
	})
	c.idleTimer = time.AfterFunc(c.cfg.IdleTimeout, func() {
		c.close(closeReasonIdleTimeout)
	})
}

func (c *connection) touchIdle() {
	c.timerMu.Lock()
	if c.idleTimer != nil {
		c.idleTimer.Reset(c.cfg.IdleTimeout)
	}
	c.timerMu.Unlock()
}

func (c *connection) stopAuthTimer() {
	c.timerMu.Lock()
	if c.authTimer != nil {
		c.authTimer.Stop()
		c.authTimer = nil
	}
	c.timerMu.Unlock()
}

func (c *connection) stopTimers() {
	c.timerMu.Lock()
	if c.authTimer != nil {
		c.authTimer.Stop()
		c.authTimer = nil
	}
	if c.idleTimer != nil {
		c.idleTimer.Stop()
		c.idleTimer = nil
	}
	if c.pongTimer != nil {
		c.pongTimer.Stop()
		c.pongTimer = nil
	}
	c.timerMu.Unlock()
}

// close stops the connection immediately; queued frames are discarded.
func (c *connection) close(reason closeReason) {
	c.closeOnce.Do(func() {
		c.setReason(reason)
		c.stopTimers()
		close(c.closeCh)
	})
}

// closeAfterWrite lets the writer flush the pending queue and then send the
// close frame. It is used when the device must receive a final payload (for
// example an authentication failure response) before the connection ends.
func (c *connection) closeAfterWrite(reason closeReason) {
	c.closeOnce.Do(func() {
		c.setReason(reason)
		c.stopTimers()
		close(c.gracefulCh)
	})
}

func (c *connection) setReason(reason closeReason) {
	c.reasonMu.Lock()
	c.reason = reason
	c.reasonMu.Unlock()
}

func (c *connection) closeReason() closeReason {
	c.reasonMu.Lock()
	defer c.reasonMu.Unlock()
	return c.reason
}

func (c *connection) cleanup() {
	c.close(closeReasonNormal)
	// Give the writer a bounded chance to send the close frame and close the
	// underlying connection, which also unblocks the read loop.
	select {
	case <-c.writerDone:
	case <-time.After(c.cfg.WriteTimeout + closeWaitExtra):
		_ = c.ws.Close()
	}
	c.releaseCommandSubscription()
	c.mgr.remove(c)
	if err := c.subscriber.Unsubscribe(c.cfg.responseChannel(c.id)); err != nil {
		log.Debug().Err(err).Str("connection_id", c.id).Msg("error unsubscribing raw device response channel")
	}
	deviceID := c.session.deviceID()
	c.session.markClosed()
	c.stopTimers()
	close(c.done)
	log.Debug().Str("connection_id", c.id).Str("device_id", deviceID).
		Str("reason", string(c.closeReason())).Msg("raw device connection closed")
}
