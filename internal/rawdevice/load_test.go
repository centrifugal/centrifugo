package rawdevice

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/centrifugo/v6/internal/websocket"

	"github.com/stretchr/testify/require"
)

// loadSink records publications, forwards them to the manager and, for the
// configured event channels, records per-message latency for probes.
type loadSink struct {
	recordingSink
	manager *manager

	mu            sync.Mutex
	eventChannels map[string]struct{}
	starts        map[string]time.Time
	latencies     []time.Duration
	counts        map[string]int
	total         int64
}

func (s *loadSink) Dispatch(channel string, data []byte) {
	s.recordingSink.Dispatch(channel, data)
	s.manager.Dispatch(channel, data)
	s.mu.Lock()
	if _, ok := s.eventChannels[channel]; ok {
		s.counts[channel]++
		s.total++
		if start, ok := s.starts[channel]; ok {
			s.latencies = append(s.latencies, time.Since(start))
			delete(s.starts, channel)
		}
	}
	s.mu.Unlock()
}

func (s *loadSink) markSent(channel string) {
	s.mu.Lock()
	s.starts[channel] = time.Now()
	s.mu.Unlock()
}

func (s *loadSink) totalEvents() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

func (s *loadSink) latencySnapshot() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.latencies...)
}

func (s *loadSink) waitForAuth(t *testing.T, channel string, n int, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		var found []byte
		count := 0
		for _, p := range s.publications {
			if p.channel == channel {
				count++
				if count == n {
					found = append([]byte(nil), p.data...)
					break
				}
			}
		}
		s.mu.Unlock()
		if found != nil {
			return found
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("did not observe auth publication %d on %q", n, channel)
	return nil
}

func envInt(t *testing.T, name string, fallback int) int {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	require.NoError(t, err)
	require.Positive(t, value)
	return value
}

// TestRawDeviceLoad is skipped by default. Set CENTRIFUGO_RAWD_LOAD_N (number
// of connections) to run it, optionally CENTRIFUGO_RAWD_LOAD_M (messages per
// connection, default 50). It reports numbers and never asserts on performance.
func TestRawDeviceLoad(t *testing.T) {
	if os.Getenv("CENTRIFUGO_RAWD_LOAD_N") == "" {
		t.Skip("set CENTRIFUGO_RAWD_LOAD_N to run the raw device load test")
	}
	n := envInt(t, "CENTRIFUGO_RAWD_LOAD_N", 200)
	m := envInt(t, "CENTRIFUGO_RAWD_LOAD_M", 50)

	cfg := testConfig()
	node, err := centrifuge.New(centrifuge.Config{})
	require.NoError(t, err)
	memoryBroker, err := centrifuge.NewMemoryBroker(node, centrifuge.MemoryBrokerConfig{})
	require.NoError(t, err)
	mgr := newManager(cfg)
	sink := &loadSink{
		manager:       mgr,
		eventChannels: make(map[string]struct{}),
		starts:        make(map[string]time.Time),
		counts:        make(map[string]int),
	}
	dec := newBrokerDecorator(memoryBroker, sink)
	node.SetBroker(dec)
	require.NoError(t, node.Run())
	t.Cleanup(func() {
		mgr.closeAll(closeReasonShutdown)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mgr.waitEmpty(ctx)
		_ = node.Shutdown(context.Background())
	})
	allowAll := func(*http.Request) bool { return true }
	handler := newHandler(cfg, mgr, node, dec, newUpgrader(allowAll), allowAll)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + cfg.Path

	conns := make([]*websocket.Conn, 0, n)
	channels := make([]string, 0, n)
	t.Cleanup(func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	for i := 0; i < n; i++ {
		deviceID := fmt.Sprintf("load-dev-%d", i)
		channel := cfg.eventChannel(deviceID)
		sink.eventChannels[channel] = struct{}{}
		channels = append(channels, channel)

		conn, _, _, err := (&websocket.Dialer{}).Dial(wsURL, nil)
		require.NoError(t, err)
		conns = append(conns, conn)

		require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"token":"load"}`)))
		authData := sink.waitForAuth(t, cfg.AuthChannel, i+1, 10*time.Second)
		authEnvelope, err := decodeEnvelope(authData)
		require.NoError(t, err)
		response := buildTestEnvelope(t, authEnvelope.ConnectionID, deviceID, true, websocket.TextMessage, []byte(`{"auth":"ok"}`))
		_, err = node.Publish(cfg.responseChannel(authEnvelope.ConnectionID), response)
		require.NoError(t, err)
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
		_, _, err = conn.ReadMessage()
		require.NoError(t, err)
	}

	memBefore := readMemStats()
	goroutinesBefore := runtime.NumGoroutine()

	// Throughput phase: pipelined sends, no per-message waiting.
	expected := int64(n * m)
	start := time.Now()
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(index int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf(`{"seq":0,"device":%d}`, index))
			for j := 0; j < m; j++ {
				if err := conns[index].WriteMessage(websocket.TextMessage, payload); err != nil {
					return
				}
			}
		}(i)
	}
	wg.Wait()
	waitUntil(t, 60*time.Second, func() bool {
		return sink.totalEvents() >= expected
	}, "did not observe all upstream events")
	throughputDuration := time.Since(start)
	throughput := float64(expected) / throughputDuration.Seconds()

	// Latency phase: one in-flight probe per connection per round.
	const rounds = 5
	for round := 0; round < rounds; round++ {
		for _, channel := range channels {
			sink.markSent(channel)
		}
		wg.Add(n)
		for i := 0; i < n; i++ {
			go func(index int) {
				defer wg.Done()
				_ = conns[index].WriteMessage(websocket.TextMessage, []byte(`{"probe":true}`))
			}(i)
		}
		wg.Wait()
		waitUntil(t, 30*time.Second, func() bool {
			return len(sink.latencySnapshot()) >= n*(round+1)
		}, "did not observe all latency probes")
	}

	latencies := sink.latencySnapshot()
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	memAfter := readMemStats()
	goroutinesAfter := runtime.NumGoroutine()

	t.Logf("raw device load test: connections=%d messages_per_connection=%d total_messages=%d", n, m, expected)
	t.Logf("throughput: duration=%s total_throughput=%.0f msg/s per_connection=%.0f msg/s",
		throughputDuration.Round(time.Millisecond), throughput, throughput/float64(n))
	t.Logf("latency probes=%d p50=%s p95=%s p99=%s max=%s",
		len(latencies), percentile(latencies, 0.50), percentile(latencies, 0.95),
		percentile(latencies, 0.99), latencies[len(latencies)-1])
	t.Logf("memory: alloc_before=%d alloc_after=%d sys_after=%d goroutines_before=%d goroutines_after=%d",
		memBefore.Alloc, memAfter.Alloc, memAfter.Sys, goroutinesBefore, goroutinesAfter)
}

func percentile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	index := int(p * float64(len(values)-1))
	return values[index]
}

func readMemStats() runtime.MemStats {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats
}
