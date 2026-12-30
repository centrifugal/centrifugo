package controllers

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"
	"github.com/centrifugal/centrifugo/v6/internal/pgoutbox"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/centrifugo/v6/internal/pgschema"
	"github.com/centrifugal/centrifugo/v6/internal/tools"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
)

//go:embed controller_postgres_schema.sql
var postgresControllerSchemaTemplate string

// renderControllerTemplate substitutes the placeholders the controller schema
// recognises. Used by both the DDL render path (baseline) and (when the first
// migration ships) the migration render path — so migrations work with any
// user-configured TablePrefix without manual string-juggling per call site.
func renderControllerTemplate(template, prefix string) string {
	return strings.NewReplacer("__PREFIX__", prefix).Replace(template)
}

// tablePrefix returns the normalised `<user-prefix>_` used in this controller's
// table and function names.
func (c *PostgresController) tablePrefix() string {
	return strings.TrimRight(c.conf.TablePrefix, "_") + "_"
}

// controllerSchemaVersion is the current schema version. Bump it when the
// schema template changes in a way existing installs must pick up: a version
// below it skips the fast path, so EnsureSchema re-runs the DDL and re-creates
// the functions. Version 2: controller_publish sends the shard id as the
// NOTIFY payload.
var controllerSchemaVersion = 2

// PostgresControllerConfig configures the PostgreSQL controller.
type PostgresControllerConfig struct {
	// DSN is the primary PostgreSQL connection string.
	DSN string

	// TLS is an optional TLS configuration applied to all pools.
	TLS configtypes.TLSConfig
	// PoolSize sets the maximum number of connections in the primary pool.
	// Default: 8.
	PoolSize int
	// NumShards is the number of shards for serialized publishing. Each shard
	// has a lock row; the publish function acquires FOR UPDATE before INSERT,
	// ensuring BIGSERIAL ids are assigned in commit order within a shard.
	// Default: 1 (single shard — sufficient for controller traffic).
	NumShards int
	// TablePrefix is the user-facing namespace prefix. Default "cf".
	// Produces table names like cf_controller_messages.
	TablePrefix string
	// PollInterval is how often to poll for new control messages when idle.
	// Default: 50ms.
	PollInterval time.Duration
	// UseNotify enables LISTEN/NOTIFY for low-latency wakeup.
	// Default: true.
	UseNotify bool
	// NotifyDSN is an optional separate connection string used exclusively for
	// the LISTEN connection when UseNotify is true. Set this to a direct
	// PostgreSQL URL (bypassing PGBouncer) when DSN points at a PGBouncer
	// endpoint — PGBouncer transaction pooling mode is incompatible with
	// LISTEN/NOTIFY. If empty, the primary DSN pool is used.
	NotifyDSN string
	// PartitionRetentionDays controls how old a partition must be before
	// it is dropped. Default: 1 (control messages are ephemeral).
	PartitionRetentionDays int
	// PartitionLookaheadDays controls how many future daily partitions
	// to pre-create. Default: 2.
	PartitionLookaheadDays int
	// PartitionCleanupInterval is the ticker interval for the partitioner.
	// Default: 1m.
	PartitionCleanupInterval time.Duration
	// BatchSize is the maximum number of rows to process per batch.
	// Default: 1000.
	BatchSize int
	// ReadPool is an optional pool through which outbox workers poll new
	// control messages instead of the primary pool, e.g. a pool to a read
	// replica. Once the controller is created it owns the pool and closes it
	// when stopped.
	ReadPool *pgxpool.Pool
}

func (c *PostgresControllerConfig) setDefaults() {
	if c.PoolSize <= 0 {
		c.PoolSize = 8
	}
	if c.NumShards <= 0 {
		c.NumShards = 1
	}
	if c.TablePrefix == "" {
		c.TablePrefix = "cf"
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 50 * time.Millisecond
	}
	if c.PartitionLookaheadDays <= 0 {
		c.PartitionLookaheadDays = 2
	}
	if c.PartitionRetentionDays <= 0 {
		c.PartitionRetentionDays = 1
	}
	if c.PartitionCleanupInterval <= 0 {
		c.PartitionCleanupInterval = time.Minute
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 1000
	}
}

// controllerNames holds precomputed table/function/channel names.
type controllerNames struct {
	messages      string // e.g. cf_controller_messages
	shardLock     string // e.g. cf_controller_shard_lock
	schemaVersion string // e.g. cf_controller_schema_version
	publishFunc   string // e.g. cf_controller_publish
	notifyChannel string // e.g. cf_controller_notify
}

func newControllerNames(prefix string) controllerNames {
	// Normalize: ensure prefix ends with "_".
	p := strings.TrimRight(prefix, "_") + "_"
	return controllerNames{
		messages:      p + "controller_messages",
		shardLock:     p + "controller_shard_lock",
		schemaVersion: p + "controller_schema_version",
		publishFunc:   p + "controller_publish",
		notifyChannel: p + "controller_notify",
	}
}

// PostgresController implements centrifuge.Controller using PostgreSQL.
type PostgresController struct {
	node         *centrifuge.Node
	conf         PostgresControllerConfig
	pool         *pgxpool.Pool
	notifyPool   *pgxpool.Pool // Dedicated single-conn pool for LISTEN; nil = use pool
	readPool     *pgxpool.Pool // Pool to poll messages through; nil = use pool
	names        controllerNames
	eventHandler centrifuge.ControlEventHandler
	myNodeID     string
	closeCh      chan struct{}
	closeOnce    sync.Once
	poolsOnce    sync.Once
	cancelCtx    context.Context
	cancelFunc   context.CancelFunc
	notifier     *pgoutbox.Notifier
	// wg tracks the goroutines started by RegisterControlEventHandler.
	wg sync.WaitGroup

	// notifyListenerReady flips true after the LISTEN command succeeds. Used
	// by tests that assert NOTIFY-driven latency — a publish whose NOTIFY
	// fires before LISTEN runs would be dropped and the test would observe
	// PollInterval instead. Production tolerates this race because
	// PollInterval is the fallback.
	notifyListenerReady atomic.Bool
}

var (
	_ centrifuge.Controller = (*PostgresController)(nil)
	_ centrifuge.Closer     = (*PostgresController)(nil)
)

func NewPostgresController(node *centrifuge.Node, conf PostgresControllerConfig) (*PostgresController, error) {
	conf.setDefaults()

	if err := pgschema.ValidateTablePrefix("postgres controller", conf.TablePrefix); err != nil {
		return nil, err
	}

	ctx := context.Background()

	poolConfig, err := tools.ParsePostgresDSN(conf.DSN)
	if err != nil {
		return nil, fmt.Errorf("error parsing postgres DSN: %w", err)
	}
	poolConfig.MaxConns = int32(conf.PoolSize)
	if conf.TLS.Enabled {
		tlsCfg, err := conf.TLS.ToGoTLSConfig("postgres-controller")
		if err != nil {
			return nil, fmt.Errorf("postgres controller: TLS config: %w", err)
		}
		tools.SetPostgresTLS(poolConfig, tlsCfg)
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("error creating postgres pool: %w", err)
	}

	cancelCtx, cancelFunc := context.WithCancel(context.Background())

	c := &PostgresController{
		node:       node,
		conf:       conf,
		pool:       pool,
		names:      newControllerNames(conf.TablePrefix),
		closeCh:    make(chan struct{}),
		cancelCtx:  cancelCtx,
		cancelFunc: cancelFunc,
		notifier:   pgoutbox.NewNotifier(conf.NumShards),
		readPool:   conf.ReadPool,
	}

	if conf.NotifyDSN != "" {
		nCfg, err := tools.ParsePostgresDSN(conf.NotifyDSN)
		if err != nil {
			pool.Close()
			cancelFunc()
			return nil, fmt.Errorf("error parsing notify DSN: %w", err)
		}
		nCfg.MaxConns = 1
		if conf.TLS.Enabled {
			tlsCfg, err := conf.TLS.ToGoTLSConfig("postgres-controller")
			if err != nil {
				pool.Close()
				cancelFunc()
				return nil, fmt.Errorf("postgres controller: notify TLS config: %w", err)
			}
			tools.SetPostgresTLS(nCfg, tlsCfg)
		}
		nPool, err := pgxpool.NewWithConfig(ctx, nCfg)
		if err != nil {
			pool.Close()
			cancelFunc()
			return nil, fmt.Errorf("error creating notify pool: %w", err)
		}
		c.notifyPool = nPool
	}

	return c, nil
}

// getReadPool returns the pool to poll messages through: ReadPool if set,
// the primary pool otherwise.
func (c *PostgresController) getReadPool() *pgxpool.Pool {
	if c.readPool != nil {
		return c.readPool
	}
	return c.pool
}

func (c *PostgresController) logError(msg string, err error) {
	log.Error().Err(err).Str("controller", "postgres").Msg(msg)
}

// EnsureSchema creates the required database objects idempotently.
// reconcileShardLock ensures the shard_lock table has exactly one row for
// each shard in [0, NumShards). Called on every EnsureSchema including the
// fast path so a NumShards change between runs is picked up. A stale
// shard_lock is load-bearing, not cosmetic: a missing row makes
// `PERFORM 1 FROM shard_lock WHERE shard_id = X FOR UPDATE` lock nothing,
// breaking per-shard publish serialization and letting the outbox cursor
// skip rows whose transactions committed out of BIGSERIAL id order.
func (c *PostgresController) reconcileShardLock(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s (shard_id) SELECT generate_series(0, $1 - 1) ON CONFLICT DO NOTHING`,
		c.names.shardLock), c.conf.NumShards); err != nil {
		return fmt.Errorf("postgres controller: populate shard_lock: %w", err)
	}
	if _, err := c.pool.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s WHERE shard_id >= $1`,
		c.names.shardLock), c.conf.NumShards); err != nil {
		return fmt.Errorf("postgres controller: trim shard_lock: %w", err)
	}
	return nil
}

func (c *PostgresController) EnsureSchema(ctx context.Context) error {
	const label = "postgres-controller"

	// Read schema_version with error discrimination — see pgschema.ReadSchemaVersion.
	dbVersion, isFresh, err := pgschema.ReadSchemaVersion(ctx, c.pool, c.names.schemaVersion)
	if err != nil {
		return err
	}

	// Fast path: version current AND messages table exists AND partition shape ok.
	if !isFresh && dbVersion == controllerSchemaVersion {
		if _, probeErr := c.pool.Exec(ctx, fmt.Sprintf(
			`SELECT 1 FROM %s LIMIT 0`, c.names.messages)); probeErr == nil {
			if err := c.verifyPartitionedShape(ctx); err != nil {
				return err
			}
			if err := c.reconcileShardLock(ctx); err != nil {
				return err
			}
			return c.ensureInitialPartitions(ctx)
		}
	}

	// Reject downgrade.
	if !isFresh {
		if err := pgschema.CheckDowngrade(label, dbVersion, controllerSchemaVersion); err != nil {
			return err
		}
	}

	// The controller has no migrations registered today. When the first one
	// ships it goes here, mirroring pgmapbroker/pgstreambroker: the migrations
	// AND the DDL below run under pgschema.AcquireMigrationLock (a migration
	// running while another node's DDL creates the same functions fails), with
	// pgschema.ApplyMigrationInTx per version and a single MigrationVariant
	// (controller has just one prefix), before the DDL render below, which an
	// upgrade runs only if pgschema.DDLObjectsExist reports false. Migration
	// SQL should use the same __PREFIX__ placeholder as the schema template
	// so it works with any user-configured TablePrefix.

	// Render schema template.
	prefix := c.tablePrefix()
	schemaSQL := renderControllerTemplate(postgresControllerSchemaTemplate, prefix)

	// Split DDL from functions.
	ddl, funcs := splitControllerSchemaSQL(schemaSQL)
	for _, sql := range []string{ddl, funcs} {
		if sql == "" {
			continue
		}
		if err := c.execSchemaWithRetry(ctx, sql); err != nil {
			return err
		}
	}

	if err := c.reconcileShardLock(ctx); err != nil {
		return err
	}
	if err := c.verifyPartitionedShape(ctx); err != nil {
		return err
	}
	if err := c.ensureInitialPartitions(ctx); err != nil {
		return err
	}

	// Final schema_version write — fatal on failure (see pgmapbroker for why).
	return pgschema.SetSchemaVersion(ctx, c.pool, label, controllerSchemaVersion, []string{c.names.schemaVersion})
}

// splitControllerSchemaSQL separates DDL from function definitions.
func splitControllerSchemaSQL(sql string) (ddl, funcs string) {
	const marker = "CREATE OR REPLACE FUNCTION"
	i := strings.Index(sql, marker)
	if i < 0 {
		return sql, ""
	}
	return sql[:i], sql[i:]
}

// execSchemaWithRetry executes idempotent schema SQL, retrying the batch on
// the conflicts several nodes running the same DDL at once produce — see
// pgschema.RetrySchemaExec for the policy and for the invariant the SQL has
// to keep (one multi-statement Exec with no arguments, so the server runs it
// in a single implicit transaction that rolls back completely on failure).
func (c *PostgresController) execSchemaWithRetry(ctx context.Context, sql string) error {
	err := pgschema.RetrySchemaExec(ctx, func(ctx context.Context) error {
		_, err := c.pool.Exec(ctx, sql)
		return err
	})
	if err != nil {
		return fmt.Errorf("postgres controller: schema exec: %w", err)
	}
	return nil
}

func (c *PostgresController) verifyPartitionedShape(ctx context.Context) error {
	var isPartitioned bool
	err := c.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM pg_partitioned_table
			WHERE partrelid = $1::regclass
		)
	`, c.names.messages).Scan(&isPartitioned)
	if err != nil {
		return nil
	}
	if !isPartitioned {
		return fmt.Errorf(
			"postgres controller: %s exists but is not partitioned; "+
				"drop the existing tables manually: DROP TABLE IF EXISTS %s, %s, %s CASCADE",
			c.names.messages, c.names.messages, c.names.shardLock, c.names.schemaVersion,
		)
	}
	return nil
}

func (c *PostgresController) ensureInitialPartitions(ctx context.Context) error {
	p := c.newPartitioner()
	return p.EnsureLookaheadPartitions(ctx)
}

func (c *PostgresController) newPartitioner() *pgoutbox.Partitioner {
	return &pgoutbox.Partitioner{
		Pool:            c.pool,
		ParentTable:     c.names.messages,
		CleanupInterval: c.conf.PartitionCleanupInterval,
		LookaheadDays:   c.conf.PartitionLookaheadDays,
		RetentionDays:   c.conf.PartitionRetentionDays,
		ErrorFn:         c.logError,
	}
}

// RegisterControlEventHandler is called once during node.Run(). It stores
// the event handler and starts the background workers (outbox poller,
// notification listener, partitioner).
func (c *PostgresController) RegisterControlEventHandler(h centrifuge.ControlEventHandler) error {
	c.eventHandler = h
	c.myNodeID = c.node.ID()

	// Read the cursors before launching worker goroutines, so that any message
	// committed after RegisterControlEventHandler returns is delivered: a
	// goroutine scheduled late could see the id of that message as MAX(id) and
	// skip it. A cursor must not default to 0 when the read fails, all the
	// control messages kept would be handled again. Same as in
	// pgmapbroker/pgstreambroker.
	cursors := make([]int64, c.conf.NumShards)
	for i := range cursors {
		cursor, err := c.initCursor(c.cancelCtx, c.getReadPool(), i)
		if err != nil {
			return fmt.Errorf("postgres controller: init outbox cursor of shard %d: %w", i, err)
		}
		cursors[i] = cursor
	}

	// Start one outbox worker per shard. With NumShards=1 (default),
	// a single worker polls all messages.
	for i, cursor := range cursors {
		c.goWorker(func() { c.runOutboxWorker(i, cursor) })
	}

	// Start notification listener if enabled.
	if c.conf.UseNotify {
		c.goWorker(c.runNotificationListener)
	}

	// Start partition maintenance.
	partitioner := c.newPartitioner()
	c.goWorker(func() { partitioner.Run(c.cancelCtx, c.closeCh) })

	log.Info().Str("controller", "postgres").Msg("postgres controller running")
	return nil
}

// PublishControl sends a control message. If nodeID is empty, the message
// is broadcast to all nodes. If nodeID is set, only that node will process it.
func (c *PostgresController) PublishControl(data []byte, nodeID, _ string) error {
	_, err := c.pool.Exec(c.cancelCtx,
		fmt.Sprintf(`SELECT %s($1, $2, $3)`, c.names.publishFunc),
		data, nodeID, c.conf.NumShards,
	)
	if err != nil {
		return fmt.Errorf("postgres controller: publish: %w", err)
	}
	return nil
}

func (c *PostgresController) goWorker(f func()) {
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		f()
	}()
}

// Run blocks until ctx is cancelled, then closes the controller.
func (c *PostgresController) Run(ctx context.Context) error {
	<-ctx.Done()
	_ = c.Close(context.Background())
	return ctx.Err()
}

// Close stops the background workers, waits for them until ctx is done, then
// closes the pools. It may be called more than once, also on a controller
// whose workers never started.
func (c *PostgresController) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		close(c.closeCh)
		c.cancelFunc()
	})
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	c.poolsOnce.Do(func() {
		if c.notifyPool != nil {
			c.notifyPool.Close()
		}
		c.pool.Close()
		if c.readPool != nil {
			c.readPool.Close()
		}
	})
	return err
}

// initCursor bootstraps a worker cursor from MAX(id) of its shard in the
// messages table.
//
// The cursor is per shard: ids follow the commit order only within a shard, so
// MAX(id) of the whole table may be ahead of a row of this shard which is not
// committed yet. The pool must be the one the worker polls: a replica may not
// have replayed the rows the primary already has.
func (c *PostgresController) initCursor(ctx context.Context, pool *pgxpool.Pool, shardID int) (int64, error) {
	var cursor int64
	err := pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(MAX(id), 0) FROM %s WHERE shard_id = $1`, c.names.messages), shardID).Scan(&cursor)
	return cursor, err
}

// runOutboxWorker polls the messages table for new control messages
// belonging to the given shard. initialCursor is captured by the InitCursor
// closure so the worker does not re-query MAX(id) inside its goroutine —
// see RegisterControlEventHandler for the race this avoids.
func (c *PostgresController) runOutboxWorker(shardIdx int, initialCursor int64) {
	w := &pgoutbox.Worker{
		Pool:         c.getReadPool(),
		ShardIDs:     []int{shardIdx},
		PollInterval: c.conf.PollInterval,
		NotifyCh:     c.notifier.C(shardIdx),
		// A replica may not have replayed the notified rows yet.
		EmptyReadRetryDelay: pgoutbox.EmptyReadRetryDelayFor(c.getReadPool(), c.pool),
		InitCursor: func(ctx context.Context, p *pgxpool.Pool) (int64, error) {
			return initialCursor, nil
		},
		ProcessBatch: c.processControlBatch,
		ErrorFn:      c.logError,
	}
	w.Run(c.cancelCtx, c.closeCh)
}

// runNotificationListener listens for NOTIFY on the controller channel.
func (c *PostgresController) runNotificationListener() {
	pool := c.pool
	if c.notifyPool != nil {
		pool = c.notifyPool
	}
	l := &pgoutbox.NotificationListener{
		Pool:     pool,
		Channel:  c.names.notifyChannel,
		Notifier: c.notifier,
		ErrorFn:  c.logError,
		OnReady:  func() { c.notifyListenerReady.Store(true) },
	}
	l.Run(c.cancelCtx, c.closeCh)
}

// processControlBatch reads a batch of control messages from the outbox
// and dispatches them to the event handler.
func (c *PostgresController) processControlBatch(
	ctx context.Context, pool *pgxpool.Pool, cursor int64, shardIDs []int,
) (int, int64, error) {
	rows, err := pool.Query(ctx, fmt.Sprintf(`
		SELECT id, node_id, data
		  FROM %s
		 WHERE id > $1 AND shard_id = ANY($3)
		 ORDER BY id
		 LIMIT $2
	`, c.names.messages), cursor, c.conf.BatchSize, shardIDs)
	if err != nil {
		return 0, cursor, fmt.Errorf("postgres controller: outbox query: %w", err)
	}
	defer rows.Close()

	count := 0
	maxID := cursor
	for rows.Next() {
		var id int64
		var nodeID string
		var data []byte
		if err := rows.Scan(&id, &nodeID, &data); err != nil {
			return count, maxID, fmt.Errorf("postgres controller: outbox scan: %w", err)
		}
		if id > maxID {
			maxID = id
		}
		count++

		// Filter targeted messages.
		if nodeID != "" && nodeID != c.myNodeID {
			continue
		}
		if err := c.eventHandler.HandleControl(data); err != nil {
			c.logError("handle control message", err)
		}
	}
	if err := rows.Err(); err != nil {
		return count, maxID, fmt.Errorf("postgres controller: outbox rows: %w", err)
	}

	return count, maxID, nil
}
