package rawdevice

import (
	"encoding/json"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

func TestEncodeUpstreamKeepsPayloadBytes(t *testing.T) {
	payload := []byte("{\"spaces\":   [1,  2],\n \"esc\":\"quote\\\" backslash\\\\ newline\\n unicode\\u4e2d\", \"num\":1e3, \"one\":1.0, \"big\":12345678901234567890, \"html\":\"<a>&\", \"cn\":\"中文\", \"emoji\":\"😀\"}")
	got := encodeUpstream("", "cid", "", websocket.TextMessage, payload)
	want := `{"connection_id":"cid","message_type":1,"payload":` + string(payload) + `}`
	require.Equal(t, want, string(got))
}

func TestEncodeUpstreamIncludesDeviceIDAfterConnectionID(t *testing.T) {
	got := encodeUpstream("", "c\"1", "d\\2", 2, []byte("null"))
	want := `{"connection_id":"c\"1","device_id":"d\\2","message_type":2,"payload":null}`
	require.Equal(t, want, string(got))
}

func TestEncodeUpstreamIncludesEventIDFirst(t *testing.T) {
	payload := []byte(`{"n": 1.0e+3, "s": "\u00e9", "arr": [ true, null ]}`)
	got := encodeUpstream("evt-1", "cid", "dev1", websocket.TextMessage, payload)
	want := `{"event_id":"evt-1","connection_id":"cid","device_id":"dev1","message_type":1,"payload":` + string(payload) + `}`
	require.Equal(t, want, string(got))

	env, err := decodeEnvelope(got)
	require.NoError(t, err)
	require.Equal(t, "evt-1", env.EventID)
	require.Equal(t, string(payload), string(env.Payload))
}

func TestEncodeUpstreamOmitsEmptyEventID(t *testing.T) {
	got := encodeUpstream("", "cid", "", websocket.TextMessage, []byte(`{}`))
	want := `{"connection_id":"cid","message_type":1,"payload":{}}`
	require.Equal(t, want, string(got))
}

func TestDecodeEnvelopeKeepsPayloadBytes(t *testing.T) {
	payload := "{ \"spaces\" :  [ 1 , 2 ] ,\n\t\"esc\":\"\\u4e2d\\n\\\"q\\\"\", \"html\":\"<>&\", \"emoji\":\"😀\" }"
	raw := `{"connection_id":"cid","success":true,"device_id":"dev","message_type":1,"payload":` + payload + `}`
	env, err := decodeEnvelope([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, "cid", env.ConnectionID)
	require.Equal(t, "dev", env.DeviceID)
	require.Equal(t, websocket.TextMessage, env.MessageType)
	require.NotNil(t, env.Success)
	require.True(t, *env.Success)
	require.Equal(t, payload, string(env.Payload))
}

func TestDecodeEnvelopeRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{name: "not json", data: `not json`},
		{name: "missing connection id", data: `{"message_type":1,"payload":{}}`},
		{name: "missing payload", data: `{"connection_id":"cid","message_type":1}`},
		{name: "invalid payload", data: `{"connection_id":"cid","message_type":1,"payload":nope}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeEnvelope([]byte(tc.data))
			require.Error(t, err)
		})
	}
}

func TestEnvelopeRoundTripPreservesDecodedPayload(t *testing.T) {
	payload := []byte(`{"n": 1.0e+3, "s": "\u00e9", "arr": [ true, null ]}`)
	encoded := encodeUpstream("", "cid", "", websocket.TextMessage, payload)
	var envelope Envelope
	require.NoError(t, json.Unmarshal(encoded, &envelope))
	require.Equal(t, string(payload), string(envelope.Payload))
}

func TestChannelNames(t *testing.T) {
	cfg := testConfig()
	require.Equal(t, "$connection:abc:response", cfg.responseChannel("abc"))
	require.Equal(t, "$device:dev1:event", cfg.eventChannel("dev1"))
	require.Equal(t, "$device:dev1:cmd", cfg.commandChannel("dev1"))
}
