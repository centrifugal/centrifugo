package rawdevice

import (
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/websocket"
)

func BenchmarkEncodeUpstreamEnvelope(b *testing.B) {
	payload := []byte(`{"event":"telemetry","value":123.456,"labels":["a","b","c"]}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = encodeUpstream("", "0b4c2e9e-1e1a-4c94-9f47-8d3a2f0c1b2a", "device-1", websocket.TextMessage, payload)
	}
}

func BenchmarkDecodeAuthResponse(b *testing.B) {
	data := []byte(`{"connection_id":"0b4c2e9e-1e1a-4c94-9f47-8d3a2f0c1b2a","device_id":"device-1","success":true,"message_type":1,"payload":{"auth":"ok"}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := decodeAuthResponse(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeCommandEnvelope(b *testing.B) {
	data := []byte(`{"device_id":"device-1","message_type":1,"payload":{"command":"reboot"}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := decodeCommandEnvelope(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDispatchCommand(b *testing.B) {
	cfg := testConfig()
	cfg.WriteQueueSize = 1024
	mgr := newManager(cfg)
	c := newFakeConnection(cfg, &fakePublisher{})
	c.id = "bench-connection"
	c.session = newSession("bench-connection")
	c.mgr = mgr
	c.subscriber = &fakeSubscriber{}
	if !mgr.reserve() || !mgr.add(c) {
		b.Fatal("failed to register benchmark connection")
	}
	if !c.session.markAuthenticating() || !c.session.completeAuth("bench-connection", "device-1") {
		b.Fatal("failed to authenticate benchmark connection")
	}
	if _, ok := mgr.bindDevice("device-1", c); !ok {
		b.Fatal("failed to bind benchmark device")
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-c.writeCh:
			case <-stop:
				return
			}
		}
	}()

	data := []byte(`{"device_id":"device-1","message_type":1,"payload":{"command":"reboot"}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mgr.dispatchCommand("device-1", data)
	}
}
