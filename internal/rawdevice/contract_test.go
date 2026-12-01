package rawdevice

// These tests freeze the wire contract between the PHP EasySwoole backend, the
// Centrifugo nodes and the legacy devices. The simulated PHP consumer is the
// broker observation sink: it sees exactly the bytes published into the frozen
// channels and publishes the frozen response/command envelopes back. The
// simulated device is a real WebSocket client of the real handler backed by a
// real Node and the MemoryBroker.
//
// Every expected Envelope is compared against a literal JSON skeleton instead
// of json.Marshal output, so field order, whitespace in payloads and escape
// forms are asserted byte for byte.

import (
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"
	"github.com/google/uuid"

	"github.com/stretchr/testify/require"
)

// contractRequestAuth sends the first device message, asserts the exact auth
// request Envelope bytes and returns the server generated connection id.
func contractRequestAuth(t *testing.T, env *m2Env, conn *websocket.Conn, authPayload string) string {
	t.Helper()

	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(authPayload)))
	authData := env.sink.waitForChannelCount(t, env.cfg.AuthChannel, 1, 2*time.Second)
	require.NotEmpty(t, authData)

	authEnvelope, err := decodeEnvelope(authData)
	require.NoError(t, err)
	require.NotEmpty(t, authEnvelope.ConnectionID)
	require.Equal(t, websocket.TextMessage, authEnvelope.MessageType)
	require.Equal(t, authPayload, string(authEnvelope.Payload))

	// Frozen field order and content: connection_id, message_type, payload.
	// The auth request has no device_id because the device is not trusted yet.
	expected := `{"connection_id":"` + authEnvelope.ConnectionID + `","message_type":1,"payload":` + authPayload + `}`
	require.Equal(t, expected, string(authData))

	// The connection_id in the envelope is the connection id generated for the
	// device connection, not a device supplied value.
	serverConn := env.mgr.get(authEnvelope.ConnectionID)
	require.NotNil(t, serverConn)
	require.True(t, serverConn.session.matchesConnectionID(authEnvelope.ConnectionID))
	return authEnvelope.ConnectionID
}

// contractAuthenticate performs a successful login with a frozen PHP success
// response and returns the connection id.
func contractAuthenticate(t *testing.T, env *m2Env, conn *websocket.Conn, authPayload, deviceID, responsePayload string) string {
	t.Helper()

	connectionID := contractRequestAuth(t, env, conn, authPayload)
	response := `{"connection_id":"` + connectionID + `","success":true,"device_id":"` + deviceID + `","message_type":1,"payload":` + responsePayload + `}`
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), []byte(response))
	require.NoError(t, err)

	// The device receives only the raw response payload, never the Envelope.
	env.readMessage(t, conn, []byte(responsePayload))

	active := env.mgr.deviceConnection(deviceID)
	require.NotNil(t, active, "expected device %q to be bound after a successful login", deviceID)
	require.True(t, active.session.matchesConnectionID(connectionID))
	require.Equal(t, int64(0), env.mgr.stats().AuthFailure)
	return connectionID
}

func TestContractAuthRequestPublishedAsFrozenEnvelope(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	authPayload := `{"action":"PClient/Auth/ping" , "param":{"req":"PClient/Auth/ping","n": 1.0e+3,"s":"中文 😀 <&>","esc":"\u4e2d\n\"q\""}, "seq": 42 }`
	connectionID := contractRequestAuth(t, env, conn, authPayload)
	require.NotEmpty(t, connectionID)

	// Only the auth channel is used before authentication.
	require.Empty(t, env.sink.publicationsOn(env.cfg.eventChannel("394")))
	require.Empty(t, env.sink.publicationsOn(env.cfg.commandChannel("394")))
	require.Empty(t, env.sink.publicationsOn(env.cfg.AggregateChannel))
	require.Equal(t, int64(0), env.mgr.stats().AuthSuccess)
}

func TestContractAuthSuccessWritesResponseUnchangedAndBindsDevice(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	authPayload := `{"action":"PClient/Auth/login","param":{"account":"device-394","password":"p w d"}}`
	// Whitespace, escape forms and Unicode must survive the round trip.
	responsePayload := `{ "success" : true , "token" : "a b c", "msg" : "欢迎使用 😀", "esc" : "\u4e2d\n\"q\"", "n" : 1.0e+3 }`
	connectionID := contractAuthenticate(t, env, conn, authPayload, "394", responsePayload)

	require.Equal(t, int64(1), env.mgr.stats().AuthSuccess)
	require.Equal(t, 1, env.dec.refCount(env.cfg.commandChannel("394")))
	// The response channel subscription is per connection and stays open.
	require.Equal(t, 1, env.dec.refCount(env.cfg.responseChannel(connectionID)))
}

func TestContractAuthFailureWritesPayloadThenClosesWithoutBinding(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractRequestAuth(t, env, conn, `{"action":"PClient/Auth/login","param":{"account":"device-394"}}`)
	failurePayload := `{ "error" : "invalid token", "msg" : "认证失败 😀" }`
	// A failing response must not bind an identity even if it claims a
	// device_id, and it still writes the raw payload back before closing.
	response := `{"connection_id":"` + connectionID + `","success":false,"device_id":"394","message_type":1,"payload":` + failurePayload + `}`
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), []byte(response))
	require.NoError(t, err)

	env.readMessage(t, conn, []byte(failurePayload))
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err = conn.ReadMessage()
	closeErr, ok := err.(*websocket.CloseError)
	require.True(t, ok, "expected close error, got %v", err)
	require.Equal(t, closeCodeAuthFailed, closeErr.Code)

	require.Nil(t, env.mgr.deviceConnection("394"))
	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("394")))
	waitUntil(t, time.Second, func() bool {
		return env.mgr.get(connectionID) == nil
	}, "expected rejected connection to be removed")
	require.Equal(t, int64(1), env.mgr.stats().AuthFailure)
	require.Equal(t, int64(0), env.mgr.stats().AuthSuccess)
}

func TestContractCommandEnvelopeDeliveredUnchanged(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractAuthenticate(t, env, conn,
		`{"action":"PClient/Auth/login","param":{"account":"device-394"}}`,
		"394", `{"success":true}`)

	// PHP publishes a command Envelope to $device:394:cmd; the device must only
	// receive the raw payload, with its whitespace and escapes unchanged.
	commandPayload := `{ "command" : "open-door", "params" : { "door" : 1 }, "note" : "中文 😀", "esc" : "\u4e2d\n\"q\"" }`
	command := `{"connection_id":"` + connectionID + `","device_id":"394","message_type":1,"payload":` + commandPayload + `}`
	_, err := env.node.Publish(env.cfg.commandChannel("394"), []byte(command))
	require.NoError(t, err)

	env.readMessage(t, conn, []byte(commandPayload))
	require.Equal(t, int64(1), env.mgr.stats().CommandsDelivered)
}

func TestContractAuthenticatedEventPublishedAsFrozenEnvelope(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractAuthenticate(t, env, conn,
		`{"action":"PClient/Auth/login","param":{"account":"device-394"}}`,
		"394", `{"success":true}`)

	// The second (and every later) device message is an event of the trusted
	// device and is published to $device:394:event.
	eventPayload := `{"event":"sale" , "amount": 12.50, "note":"中文 note 😀", "esc":"\u4e2d\n\"q\""}`
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(eventPayload)))

	eventData := env.sink.waitForChannelCount(t, env.cfg.eventChannel("394"), 1, 2*time.Second)
	eventEnvelope, err := decodeEnvelope(eventData)
	require.NoError(t, err)
	require.Equal(t, connectionID, eventEnvelope.ConnectionID)
	require.Equal(t, "394", eventEnvelope.DeviceID)
	require.Equal(t, websocket.TextMessage, eventEnvelope.MessageType)
	require.Equal(t, eventPayload, string(eventEnvelope.Payload))
	require.NotEmpty(t, eventEnvelope.EventID)

	expected := `{"event_id":"` + eventEnvelope.EventID + `","connection_id":"` + connectionID + `","device_id":"394","message_type":1,"payload":` + eventPayload + `}`
	require.Equal(t, expected, string(eventData))
	require.Equal(t, int64(1), env.mgr.stats().UpstreamPublished)
}

func TestContractAuthenticatedEventDualPublished(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractAuthenticate(t, env, conn,
		`{"action":"PClient/Auth/login","param":{"account":"device-394"}}`,
		"394", `{"success":true}`)

	// An authenticated business message is published to both the per-device
	// event channel and the aggregate channel with the exact same bytes.
	eventPayload := `{"event":"sale" , "amount": 12.50, "note":"中文 note 😀", "esc":"\u4e2d\n\"q\""}`
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(eventPayload)))

	eventData := env.sink.waitForChannelCount(t, env.cfg.eventChannel("394"), 1, 2*time.Second)
	aggregateData := env.sink.waitForChannelCount(t, env.cfg.AggregateChannel, 1, 2*time.Second)

	require.Equal(t, "$device:events", env.cfg.AggregateChannel)
	require.Equal(t, string(eventData), string(aggregateData))

	eventEnvelope, err := decodeEnvelope(eventData)
	require.NoError(t, err)
	require.NotEmpty(t, eventEnvelope.EventID)
	eventID, err := uuid.Parse(eventEnvelope.EventID)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), eventID.Version())
	require.Equal(t, connectionID, eventEnvelope.ConnectionID)
	require.Equal(t, "394", eventEnvelope.DeviceID)
	require.Equal(t, websocket.TextMessage, eventEnvelope.MessageType)
	require.Equal(t, eventPayload, string(eventEnvelope.Payload))

	require.Equal(t, int64(1), env.mgr.stats().UpstreamPublished)
	require.Equal(t, int64(1), env.mgr.stats().AggregatePublished)
}

func TestContractAggregateOnlyForAuthenticatedEvents(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractRequestAuth(t, env, conn,
		`{"action":"PClient/Auth/login","param":{"account":"device-394"}}`)
	// The auth request itself never reaches the aggregate channel.
	require.Empty(t, env.sink.publicationsOn(env.cfg.AggregateChannel))

	// A business message sent while the login is in flight is dropped and must
	// not enter the aggregate channel either.
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"early":true}`)))
	waitUntil(t, time.Second, func() bool {
		return env.mgr.stats().DroppedMessages == 1
	}, "expected message during authentication to be dropped")
	require.Empty(t, env.sink.publicationsOn(env.cfg.AggregateChannel))

	// Completing the login does not aggregate anything on its own.
	responsePayload := `{"success":true}`
	response := `{"connection_id":"` + connectionID + `","success":true,"device_id":"394","message_type":1,"payload":` + responsePayload + `}`
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), []byte(response))
	require.NoError(t, err)
	env.readMessage(t, conn, []byte(responsePayload))
	require.Equal(t, int64(1), env.mgr.stats().AuthSuccess)
	require.Empty(t, env.sink.publicationsOn(env.cfg.AggregateChannel))

	// Only a business message from the now trusted device is aggregated.
	eventPayload := `{"event":"sale", "note":"中文 😀"}`
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(eventPayload)))
	aggregateData := env.sink.waitForChannelCount(t, env.cfg.AggregateChannel, 1, 2*time.Second)
	aggregateEnvelope, err := decodeEnvelope(aggregateData)
	require.NoError(t, err)
	require.Equal(t, "394", aggregateEnvelope.DeviceID)
	require.Equal(t, eventPayload, string(aggregateEnvelope.Payload))
	require.Len(t, env.sink.publicationsOn(env.cfg.AggregateChannel), 1)
}

func TestContractEventIDsUnique(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	contractAuthenticate(t, env, conn,
		`{"action":"PClient/Auth/login","param":{"account":"device-394"}}`,
		"394", `{"success":true}`)

	// Two distinct business messages must get distinct server generated
	// event ids and are dual published with identical bytes.
	firstPayload := `{"event":"sale", "n": 1}`
	secondPayload := `{"event":"sale", "n": 2}`
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(firstPayload)))
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(secondPayload)))

	eventData1 := env.sink.waitForChannelCount(t, env.cfg.eventChannel("394"), 1, 2*time.Second)
	eventData2 := env.sink.waitForChannelCount(t, env.cfg.eventChannel("394"), 2, 2*time.Second)
	aggregateData1 := env.sink.waitForChannelCount(t, env.cfg.AggregateChannel, 1, 2*time.Second)
	aggregateData2 := env.sink.waitForChannelCount(t, env.cfg.AggregateChannel, 2, 2*time.Second)

	eventEnvelope1, err := decodeEnvelope(eventData1)
	require.NoError(t, err)
	eventEnvelope2, err := decodeEnvelope(eventData2)
	require.NoError(t, err)

	require.NotEmpty(t, eventEnvelope1.EventID)
	require.NotEmpty(t, eventEnvelope2.EventID)
	require.NotEqual(t, eventEnvelope1.EventID, eventEnvelope2.EventID)
	eventID1, err := uuid.Parse(eventEnvelope1.EventID)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), eventID1.Version())
	eventID2, err := uuid.Parse(eventEnvelope2.EventID)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), eventID2.Version())

	require.Equal(t, string(eventData1), string(aggregateData1))
	require.Equal(t, string(eventData2), string(aggregateData2))
	require.Equal(t, firstPayload, string(eventEnvelope1.Payload))
	require.Equal(t, secondPayload, string(eventEnvelope2.Payload))
	require.Equal(t, int64(2), env.mgr.stats().AggregatePublished)
}

func TestContractAuthResponseMissingSuccessIsDropped(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractRequestAuth(t, env, conn, `{"action":"PClient/Auth/login","param":{"account":"device-394"}}`)
	// No "success" field: PHP broke the frozen contract, so nothing may be
	// bound or written to the device.
	broken := `{"connection_id":"` + connectionID + `","device_id":"394","message_type":1,"payload":{ "leak" : true }}`
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), []byte(broken))
	require.NoError(t, err)

	waitUntil(t, time.Second, func() bool {
		return env.mgr.stats().InvalidAuthResponses == 1
	}, "expected the malformed auth response to be counted")

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err, "device must not receive a malformed auth response")

	require.Nil(t, env.mgr.deviceConnection("394"))
	require.Equal(t, int64(0), env.mgr.stats().AuthSuccess)
	require.Equal(t, 0, env.dec.refCount(env.cfg.commandChannel("394")))
}

func TestContractMismatchedConnectionIDIsDropped(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractRequestAuth(t, env, conn, `{"action":"PClient/Auth/login","param":{"account":"device-394"}}`)

	// Wrong connection_id inside the Envelope: no session matches it.
	wrongID := `00000000-0000-0000-0000-000000000000`
	mismatched := `{"connection_id":"` + wrongID + `","success":true,"device_id":"394","message_type":1,"payload":{ "leak" : 1 }}`
	_, err := env.node.Publish(env.cfg.responseChannel(connectionID), []byte(mismatched))
	require.NoError(t, err)

	// Correct connection_id but published to a different response channel must
	// also be rejected to keep responses isolated per connection.
	wrongChannel := env.cfg.ConnectionResponsePrefix + connectionID + ":response-other"
	_, err = env.node.Publish(wrongChannel, []byte(`{"connection_id":"`+connectionID+`","success":true,"device_id":"394","message_type":1,"payload":{ "leak" : 2 }}`))
	require.NoError(t, err)

	waitUntil(t, time.Second, func() bool {
		return env.mgr.stats().InvalidAuthResponses == 2
	}, "expected both mismatched auth responses to be counted")

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err, "device must not receive a mismatched auth response")

	require.Nil(t, env.mgr.deviceConnection("394"))
	require.Equal(t, int64(0), env.mgr.stats().AuthSuccess)
}

func TestContractBinaryFrameClosesConnection(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	// The frozen contract is text JSON only: a binary frame is rejected before
	// any auth request could be published.
	require.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte{0x01, 0x02, 0x03}))
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err := conn.ReadMessage()
	closeErr, ok := err.(*websocket.CloseError)
	require.True(t, ok, "expected close error, got %v", err)
	require.Equal(t, websocket.CloseUnsupportedData, closeErr.Code)

	require.Empty(t, env.sink.publicationsOn(env.cfg.AuthChannel))
}

func TestContractUnknownChannelPublicationIsNotDelivered(t *testing.T) {
	env := newM2Env(t)
	conn := env.dial(t)

	connectionID := contractAuthenticate(t, env, conn,
		`{"action":"PClient/Auth/login","param":{"account":"device-394"}}`,
		"394", `{"success":true}`)
	active := env.mgr.deviceConnection("394")
	require.NotNil(t, active)

	// A publication on an unknown channel (even one that looks device related)
	// must not be written to the device.
	unknown := `{"connection_id":"` + connectionID + `","device_id":"394","message_type":1,"payload":{ "leak" : true }}`
	_, err := env.node.Publish(env.cfg.eventChannel("394")+"unknown", []byte(unknown))
	require.NoError(t, err)
	_, err = env.node.Publish("unrelated-channel", []byte(unknown))
	require.NoError(t, err)

	// A command channel publication which is not a valid Envelope is dropped
	// and counted instead of reaching the device.
	_, err = env.node.Publish(env.cfg.commandChannel("394"),
		[]byte(`{"connection_id":"`+connectionID+`","device_id":"394","message_type":1}`))
	require.NoError(t, err)
	waitUntil(t, time.Second, func() bool {
		return env.mgr.stats().CommandsDropped == 1
	}, "expected the malformed command to be counted")

	require.NoError(t, conn.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, _, err = conn.ReadMessage()
	require.Error(t, err, "device must not receive publications from unknown channels")

	require.Same(t, active, env.mgr.deviceConnection("394"))
	require.Equal(t, int64(0), env.mgr.stats().CommandsDelivered)
}
