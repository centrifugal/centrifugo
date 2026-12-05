package app

import (
	"context"
	"fmt"
	"reflect"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/confighelpers"
	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/controllers"
	"github.com/centrifugal/centrifugo/v6/internal/natsbroker"
	"github.com/centrifugal/centrifugo/v6/internal/pgmapbroker"
	"github.com/centrifugal/centrifugo/v6/internal/pgstreambroker"

	"github.com/centrifugal/centrifuge"
	"github.com/rs/zerolog/log"
)

// configureEngines creates the broker, presence manager and controller and
// sets them on the node.
func (a *App) configureEngines() error {
	broker, presenceManager, err := a.createEngines()
	if err != nil {
		return err
	}
	cfg := a.container.Config()
	if cfg.Controller.Enabled {
		controller, err := controllers.New(a.node, cfg.Controller)
		if err != nil {
			return fmt.Errorf("error creating controller: %v", err)
		}
		// The node doesn't close its controller.
		a.closeOnStop("controller", controller)
		if controller != nil {
			a.node.SetController(controller)
		}
	}
	a.node.SetBroker(broker)
	a.node.SetPresenceManager(presenceManager)
	return nil
}

// createEngines creates the broker and the presence manager.
func (a *App) createEngines() (centrifuge.Broker, centrifuge.PresenceManager, error) {
	node := a.node
	cfgContainer := a.container
	cfg := cfgContainer.Config()

	var broker centrifuge.Broker
	var presenceManager centrifuge.PresenceManager

	if !cfg.Broker.Enabled || !cfg.PresenceManager.Enabled {
		var err error
		var engineMode string
		switch cfg.Engine.Type {
		case "memory":
			broker, presenceManager, err = createMemoryEngine(node, orderedPresenceCheck(cfgContainer))
		case "redis":
			var redisBroker *centrifuge.RedisBroker
			redisBroker, presenceManager, engineMode, err = a.createRedisEngine(node, cfgContainer)
			if redisBroker != nil {
				broker = redisBroker
			}
		default:
			return nil, nil, fmt.Errorf("unknown engine type: %s", cfg.Engine.Type)
		}
		event := log.Info().Str("engine_type", cfg.Engine.Type)
		if engineMode != "" {
			event.Str("engine_mode", engineMode)
		}
		event.Msg("initializing engine")
		a.closeOnStop("engine broker", broker)
		a.closeOnStop("engine presence manager", presenceManager)
		if err != nil {
			return nil, nil, fmt.Errorf("error creating engine: %v", err)
		}
	} else {
		log.Info().Msgf("both broker and presence manager enabled, skip engine initialization")
	}

	// Join/leave are delivered by the presence manager. Without an explicit
	// one, an engine memory presence manager would keep a distributed
	// broker's join/leave on each node: it follows the broker instead
	// (keeping presence data in node memory where it was, except with a
	// Redis broker, which gets the Redis presence manager).
	followBroker := cfg.Broker.Enabled && !cfg.PresenceManager.Enabled && cfg.Engine.Type == "memory"
	var brokerPresenceManager centrifuge.PresenceManager

	if cfg.Broker.Enabled {
		var err error
		var brokerMode string
		// The engine's broker is replaced: close it.
		if broker != nil {
			if c, ok := broker.(centrifuge.Closer); ok {
				_ = c.Close(context.Background())
			}
			broker = nil
		}
		switch cfg.Broker.Type {
		case "memory":
			broker, err = createMemoryBroker(node)
		case "redis":
			var redisBroker *centrifuge.RedisBroker
			var redisShards []*centrifuge.RedisShard
			redisBroker, redisShards, brokerMode, err = a.createRedisBroker(node, cfgContainer)
			if redisBroker != nil {
				broker = redisBroker
			}
			if err == nil && followBroker {
				brokerPresenceManager, err = confighelpers.CentrifugeRedisPresenceManager(
					node, cfg.Broker.Redis.Prefix, redisShards, configtypes.RedisPresenceManagerCommon{}, redisOrderedPresence(cfgContainer))
			}
		case "nats":
			var natsBroker *natsbroker.NatsBroker
			natsBroker, err = NatsBroker(node, cfgContainer)
			if natsBroker != nil {
				broker = natsBroker
				if followBroker {
					brokerPresenceManager, err = natsbroker.NewPresenceManager(node, natsBroker, orderedPresenceCheck(cfgContainer))
				}
			}
			brokerMode = "nats"
		case "postgres":
			var pgBroker *pgstreambroker.PostgresStreamBroker
			pgBroker, err = createPostgresStreamBroker(node, cfg.Broker.Postgres)
			if pgBroker != nil {
				broker = pgBroker
				if followBroker {
					brokerPresenceManager, err = pgstreambroker.NewPresenceManager(node, pgBroker, orderedPresenceCheck(cfgContainer))
				}
			}
			brokerMode = "postgres"
		default:
			return nil, nil, fmt.Errorf("unknown broker type: %s", cfg.Broker.Type)
		}
		a.closeOnStop("broker", broker)
		if err != nil {
			return nil, nil, fmt.Errorf("error creating broker: %v", err)
		}
		event := log.Info().Str("broker_type", cfg.Broker.Type)
		if brokerMode != "" {
			event.Str("broker_mode", brokerMode)
		}
		event.Msg("broker is enabled, using it instead of broker from engine")
	} else {
		log.Info().Msgf("explicit broker not provided, using the one from engine")
	}

	if cfg.PresenceManager.Enabled {
		var err error
		var presenceManagerMode string
		// The engine's presence manager is replaced: close it.
		if presenceManager != nil {
			if c, ok := presenceManager.(centrifuge.Closer); ok {
				_ = c.Close(context.Background())
			}
		}
		switch cfg.PresenceManager.Type {
		case "memory":
			presenceManager, err = createMemoryPresenceManager(node, orderedPresenceCheck(cfgContainer))
		case "redis":
			presenceManager, presenceManagerMode, err = a.createRedisPresenceManager(node, cfgContainer)
		default:
			return nil, nil, fmt.Errorf("unknown presence manager type: %s", cfg.PresenceManager.Type)
		}
		a.closeOnStop("presence manager", presenceManager)
		if err != nil {
			return nil, nil, fmt.Errorf("error creating presence manager: %v", err)
		}
		event := log.Info().Str("presence_manager_type", cfg.PresenceManager.Type)
		if presenceManagerMode != "" {
			event.Str("presence_manager_mode", presenceManagerMode)
		}
		event.Msg("presence manager is enabled, using it instead of presence manager from engine")
	} else if brokerPresenceManager != nil {
		// The engine's memory presence manager is replaced: close it.
		if c, ok := presenceManager.(centrifuge.Closer); ok {
			_ = c.Close(context.Background())
		}
		presenceManager = brokerPresenceManager
		a.closeOnStop("presence manager", presenceManager)
		log.Info().Str("broker_type", cfg.Broker.Type).Msg("presence manager follows the broker: join/leave go through it")
	} else {
		log.Info().Msgf("explicit presence manager not provided, using the one from engine")
	}

	return broker, presenceManager, nil
}

func createMemoryBroker(n *centrifuge.Node) (centrifuge.Broker, error) {
	brokerConf, err := memoryBrokerConfig()
	if err != nil {
		return nil, err
	}
	broker, err := centrifuge.NewMemoryBroker(n, *brokerConf)
	if err != nil {
		return nil, err
	}
	return broker, nil
}

func createPostgresStreamBroker(node *centrifuge.Node, pgCfg configtypes.PostgresStreamBroker) (*pgstreambroker.PostgresStreamBroker, error) {
	pgBrokerCfg := pgstreambroker.PostgresStreamBrokerConfig{
		DSN:                    pgCfg.DSN,
		TLS:                    pgCfg.TLS,
		PoolSize:               pgCfg.PoolSize,
		NumShards:              pgCfg.NumShards,
		CleanupInterval:        pgCfg.CleanupInterval.ToDuration(),
		IdempotentResultTTL:    pgCfg.IdempotentResultTTL.ToDuration(),
		BinaryData:             pgCfg.BinaryData,
		StreamRetention:        pgCfg.StreamRetention.ToDuration(),
		UseNotify:              pgCfg.UseNotify,
		NotifyDSN:              pgCfg.NotifyDSN,
		TablePrefix:            pgCfg.TablePrefix,
		PartitionLookaheadDays: pgCfg.PartitionLookaheadDays,
		PartitionRetentionDays: pgCfg.PartitionRetentionDays,
		Outbox: pgstreambroker.OutboxConfig{
			PollInterval: pgCfg.Outbox.PollInterval.ToDuration(),
			BatchSize:    pgCfg.Outbox.BatchSize,
		},
	}
	broker, err := pgstreambroker.NewPostgresStreamBroker(node, pgBrokerCfg)
	if err != nil {
		return nil, fmt.Errorf("error creating Postgres stream broker: %w", err)
	}
	if !pgCfg.SkipSchemaInit {
		if schemaErr := broker.EnsureSchema(context.Background()); schemaErr != nil {
			_ = broker.Close(context.Background())
			return nil, fmt.Errorf("error initializing Postgres stream broker schema: %w", schemaErr)
		}
	}
	return broker, nil
}

func createMemoryPresenceManager(n *centrifuge.Node, ordered func(string) bool) (centrifuge.PresenceManager, error) {
	presenceManagerConf, err := memoryPresenceManagerConfig(ordered)
	if err != nil {
		return nil, err
	}
	return centrifuge.NewMemoryPresenceManager(n, *presenceManagerConf)
}

func createMemoryEngine(n *centrifuge.Node, ordered func(string) bool) (centrifuge.Broker, centrifuge.PresenceManager, error) {
	broker, err := createMemoryBroker(n)
	if err != nil {
		return nil, nil, err
	}
	presenceManager, err := createMemoryPresenceManager(n, ordered)
	if err != nil {
		return nil, nil, err
	}
	return broker, presenceManager, nil
}

func memoryBrokerConfig() (*centrifuge.MemoryBrokerConfig, error) {
	return &centrifuge.MemoryBrokerConfig{}, nil
}

func memoryPresenceManagerConfig(ordered func(string) bool) (*centrifuge.MemoryPresenceManagerConfig, error) {
	return &centrifuge.MemoryPresenceManagerConfig{OrderedPresence: ordered}, nil
}

// orderedPresenceCheck tells presence managers which channels have ordered
// presence (presence_ordered), through the current config: a reload turns it
// on or off. Turned on for a channel with members, they get a join time at
// their next presence update.
func orderedPresenceCheck(cfgContainer *config.Container) func(string) bool {
	return func(channel string) bool {
		chOpts, ok, err := cfgContainer.ChannelOptionsRef(channel)
		return err == nil && ok && chOpts.PresenceOrdered
	}
}

// redisOrderedPresence is the ordered presence of a Redis presence manager:
// refused at start where it is not available and the config has it.
func redisOrderedPresence(cfgContainer *config.Container) confighelpers.OrderedPresence {
	return confighelpers.OrderedPresence{
		Check:      orderedPresenceCheck(cfgContainer),
		Configured: cfgContainer.Config().HasPresenceOrdered(),
	}
}

func NatsBroker(node *centrifuge.Node, cfgContainer *config.Container) (*natsbroker.NatsBroker, error) {
	broker, err := natsbroker.New(node, cfgContainer.Config().Broker.Nats)
	if err != nil {
		return nil, err
	}
	broker.SetRawModeDataCheck(rawModeDataCheck(cfgContainer))
	return broker, nil
}

// rawModeDataCheck applies publication_data_format of a channel to messages
// which come from Nats in raw mode. They do not go through the publish API,
// where the format is checked otherwise. Only a format which asks for JSON is
// checked: raw mode has always passed on messages without data.
func rawModeDataCheck(cfgContainer *config.Container) func(channel string, data []byte) error {
	return func(channel string, data []byte) error {
		chOpts, ok, err := cfgContainer.ChannelOptionsRef(channel)
		if err != nil || !ok {
			return nil
		}
		switch chOpts.PublicationDataFormat {
		case configtypes.PublicationDataFormatJSON, configtypes.PublicationDataFormatJSONObject:
			return config.ValidatePublicationData(data, chOpts.PublicationDataFormat)
		}
		return nil
	}
}

func (a *App) createRedisEngine(n *centrifuge.Node, cfgContainer *config.Container) (*centrifuge.RedisBroker, centrifuge.PresenceManager, string, error) {
	cfg := cfgContainer.Config()
	redisShards, mode, err := a.redisShards("engine", n, cfg.Engine.Redis.Redis)
	if err != nil {
		return nil, nil, mode, fmt.Errorf("error creating Redis shards: %w", err)
	}

	var broker *centrifuge.RedisBroker
	if !cfg.Broker.Enabled {
		broker, err = confighelpers.CentrifugeRedisBroker(
			n, cfg.Engine.Redis.Prefix, redisShards, cfg.Engine.Redis.RedisBrokerCommon, false)
		if err != nil {
			return nil, nil, mode, fmt.Errorf("error creating Redis broker: %w", err)
		}
	}
	var presenceManager centrifuge.PresenceManager
	if !cfg.PresenceManager.Enabled {
		presenceManager, err = confighelpers.CentrifugeRedisPresenceManager(
			n, cfg.Engine.Redis.Prefix, redisShards, cfg.Engine.Redis.RedisPresenceManagerCommon, redisOrderedPresence(cfgContainer))
		if err != nil {
			return broker, nil, mode, fmt.Errorf("error creating Redis presence manager: %w", err)
		}
	}
	return broker, presenceManager, mode, nil
}

func (a *App) createRedisBroker(n *centrifuge.Node, cfgContainer *config.Container) (*centrifuge.RedisBroker, []*centrifuge.RedisShard, string, error) {
	cfg := cfgContainer.Config()
	redisShards, mode, err := a.redisShards("broker", n, cfg.Broker.Redis.Redis)
	if err != nil {
		return nil, nil, "", fmt.Errorf("error creating Redis shards: %w", err)
	}
	broker, err := confighelpers.CentrifugeRedisBroker(
		n, cfg.Broker.Redis.Prefix, redisShards, cfg.Broker.Redis.RedisBrokerCommon, false)
	if err != nil {
		return nil, redisShards, mode, fmt.Errorf("error creating Redis broker: %w", err)
	}
	return broker, redisShards, mode, nil
}

func (a *App) createRedisPresenceManager(n *centrifuge.Node, cfgContainer *config.Container) (centrifuge.PresenceManager, string, error) {
	cfg := cfgContainer.Config()
	redisShards, mode, err := a.redisShards("presence manager", n, cfg.PresenceManager.Redis.Redis)
	if err != nil {
		return nil, "", fmt.Errorf("error creating Redis shards: %w", err)
	}
	presenceManager, err := confighelpers.CentrifugeRedisPresenceManager(
		n, cfg.PresenceManager.Redis.Prefix, redisShards, cfg.PresenceManager.Redis.RedisPresenceManagerCommon, redisOrderedPresence(cfgContainer))
	if err != nil {
		return nil, mode, fmt.Errorf("error creating Redis presence manager: %w", err)
	}
	return presenceManager, mode, nil
}

// configureMapBroker creates the map broker and sets it on the node.
func (a *App) configureMapBroker() error {
	node := a.node
	cfg := a.container.Config()
	var mapBroker centrifuge.MapBroker
	var mapBrokerMode string
	var err error
	switch cfg.MapBroker.Type {
	case "memory":
		mapBroker, err = centrifuge.NewMemoryMapBroker(node, centrifuge.MemoryMapBrokerConfig{})
	case "redis":
		var redisShards []*centrifuge.RedisShard
		redisShards, mapBrokerMode, err = a.redisShards("map broker", node, cfg.MapBroker.Redis.Redis)
		if err != nil {
			return fmt.Errorf("error creating Redis shards for map broker: %w", err)
		}
		mapBroker, err = confighelpers.CentrifugeRedisMapBroker(
			node, cfg.MapBroker.Redis.Prefix, redisShards, cfg.MapBroker.Redis.RedisMapBrokerCommon)
	case "postgres":
		pgCfg := cfg.MapBroker.Postgres
		pgBrokerCfg := pgmapbroker.PostgresMapBrokerConfig{
			DSN:                    pgCfg.DSN,
			TLS:                    pgCfg.TLS,
			PoolSize:               pgCfg.PoolSize,
			NumShards:              pgCfg.NumShards,
			TTLCheckInterval:       pgCfg.TTLCheckInterval.ToDuration(),
			CleanupInterval:        pgCfg.CleanupInterval.ToDuration(),
			IdempotentResultTTL:    pgCfg.IdempotentResultTTL.ToDuration(),
			BinaryData:             pgCfg.BinaryData,
			StreamRetention:        pgCfg.StreamRetention.ToDuration(),
			UseNotify:              pgCfg.UseNotify,
			NotifyDSN:              pgCfg.NotifyDSN,
			TablePrefix:            pgCfg.TablePrefix,
			PartitionLookaheadDays: pgCfg.PartitionLookaheadDays,
			PartitionRetentionDays: pgCfg.PartitionRetentionDays,
			Outbox: pgmapbroker.OutboxConfig{
				PollInterval: pgCfg.Outbox.PollInterval.ToDuration(),
				BatchSize:    pgCfg.Outbox.BatchSize,
			},
		}
		pgBroker, err := pgmapbroker.NewPostgresMapBroker(node, pgBrokerCfg)
		if err != nil {
			return fmt.Errorf("error creating Postgres map broker: %w", err)
		}
		if !pgCfg.SkipSchemaInit {
			if schemaErr := pgBroker.EnsureSchema(context.Background()); schemaErr != nil {
				_ = pgBroker.Close(context.Background())
				return fmt.Errorf("error initializing Postgres map broker schema: %w", schemaErr)
			}
		}
		mapBroker = pgBroker
		mapBrokerMode = "postgres"
	default:
		return fmt.Errorf("unknown map broker type: %s", cfg.MapBroker.Type)
	}
	a.closeOnStop("map broker", mapBroker)
	if err != nil {
		return fmt.Errorf("error creating map broker: %v", err)
	}
	event := log.Info().Str("map_broker_type", cfg.MapBroker.Type)
	if mapBrokerMode != "" {
		event.Str("map_broker_mode", mapBrokerMode)
	}
	event.Msg("initializing map broker")
	node.SetMapBroker(mapBroker)
	return nil
}

// closeOnStop registers a stop step closing v when it is a centrifuge.Closer.
// Engines are closed by the node too: their Close may be called twice.
func (a *App) closeOnStop(name string, v any) {
	c, ok := v.(centrifuge.Closer)
	if !ok || isNilPointer(v) {
		return
	}
	a.lifecycle.OnStop(name, c.Close)
}

// isNilPointer reports whether v holds a nil pointer.
func isNilPointer(v any) bool {
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// redisShards creates the Redis shards of an engine section and registers a
// stop step closing them. They are closed after the engines using them, which
// register their steps later.
func (a *App) redisShards(section string, n *centrifuge.Node, conf configtypes.Redis) ([]*centrifuge.RedisShard, string, error) {
	shards, mode, err := confighelpers.CentrifugeRedisShards(n, conf)
	if err != nil {
		return nil, mode, err
	}
	a.lifecycle.OnStop(section+" redis shards", func(context.Context) error {
		for _, s := range shards {
			s.Close()
		}
		return nil
	})
	return shards, mode, nil
}
