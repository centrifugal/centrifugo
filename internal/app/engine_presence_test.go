//go:build integration

package app

import (
	"context"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/client"
	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/natsbroker"
	"github.com/centrifugal/centrifugo/v6/internal/pgstreambroker"
	"github.com/centrifugal/centrifugo/v6/internal/pgtest"

	"github.com/centrifugal/centrifuge"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// Join/leave are delivered by the presence manager: without an explicit one,
// a memory engine's presence manager follows a distributed broker, so its
// join/leave still reach every node (as when the broker carried them).
func TestCreateEnginesPresenceFollowsBroker(t *testing.T) {
	pgDSN := pgtest.SchemaDSN(t)
	tests := []struct {
		name   string
		modify func(c *config.Config)
		check  func(t *testing.T, pm centrifuge.PresenceManager)
	}{
		{"memory_engine", func(c *config.Config) {}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &centrifuge.MemoryPresenceManager{}, pm)
		}},
		{"memory_broker", func(c *config.Config) {
			c.Broker.Enabled = true
			c.Broker.Type = "memory"
		}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &centrifuge.MemoryPresenceManager{}, pm)
		}},
		{"nats_broker", func(c *config.Config) {
			c.Broker.Enabled = true
			c.Broker.Type = "nats"
		}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &natsbroker.PresenceManager{}, pm)
		}},
		{"redis_broker", func(c *config.Config) {
			c.Broker.Enabled = true
			c.Broker.Type = "redis"
		}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &centrifuge.RedisPresenceManager{}, pm)
		}},
		{"postgres_broker", func(c *config.Config) {
			c.Broker.Enabled = true
			c.Broker.Type = "postgres"
			c.Broker.Postgres.DSN = pgDSN
		}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &pgstreambroker.PresenceManager{}, pm)
		}},
		{"explicit_presence_manager_wins", func(c *config.Config) {
			c.Broker.Enabled = true
			c.Broker.Type = "nats"
			c.PresenceManager.Enabled = true
			c.PresenceManager.Type = "memory"
		}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &centrifuge.MemoryPresenceManager{}, pm)
		}},
		{"redis_engine_keeps_its_presence_manager", func(c *config.Config) {
			c.Engine.Type = "redis"
			c.Broker.Enabled = true
			c.Broker.Type = "nats"
		}, func(t *testing.T, pm centrifuge.PresenceManager) {
			require.IsType(t, &centrifuge.RedisPresenceManager{}, pm)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			tt.modify(&cfg)
			container, err := config.NewContainer(cfg)
			require.NoError(t, err)
			// Its own metrics registry: the default one must stay as other
			// tests expect it.
			node, err := centrifuge.New(centrifuge.Config{Metrics: centrifuge.MetricsConfig{RegistererGatherer: prometheus.NewRegistry()}})
			require.NoError(t, err)
			a := &App{node: node, container: container, lifecycle: newLifecycle(), proxyMap: &client.ProxyMap{}}
			t.Cleanup(func() {
				for _, step := range a.lifecycle.takeStopSteps() {
					_ = step.stop(context.Background())
				}
			})
			broker, pm, err := a.createEngines()
			require.NoError(t, err)
			require.NotNil(t, broker)
			tt.check(t, pm)
		})
	}
}
