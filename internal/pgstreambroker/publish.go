package pgstreambroker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/jackc/pgx/v5"
)

// Publish writes a publication to the history table and assigns a stream
// position. The publish SQL function does the heavy lifting (atomic shard
// lock + insert-or-lock meta + version/idempotency checks + offset increment
// + history INSERT + NOTIFY) — this Go-side method just marshals options,
// converts Go zero values to NULL pointers where the SQL function uses
// COALESCE, and reshapes the result.
// Publish is the centrifuge.Broker Publish implementation. Publish count and
// latency metrics are provided by the centrifuge library at the Node level —
// the PG broker only tracks PG-specific operational metrics (cursor lag,
// partition count, cleanup rows, orphan rows).
func (e *PostgresStreamBroker) Publish(ctx context.Context, ch string, data []byte, opts centrifuge.PublishOptions) (centrifuge.PublishResult, error) {

	// Marshal Tags to JSONB.
	var tagsJSON any
	if len(opts.Tags) > 0 {
		b, err := json.Marshal(opts.Tags)
		if err != nil {
			return centrifuge.PublishResult{}, fmt.Errorf("postgres stream broker: marshal tags: %w", err)
		}
		tagsJSON = json.RawMessage(b)
	}

	// HistoryTTL → INTERVAL pointer (nil if 0).
	var historyTTL *string
	if opts.HistoryTTL > 0 {
		s := durationToIntervalString(opts.HistoryTTL)
		historyTTL = &s
	}

	// HistorySize → INTEGER pointer (nil if 0).
	var historySize *int
	if opts.HistorySize > 0 {
		n := opts.HistorySize
		historySize = &n
	}

	// HistoryMetaTTL with 3-tier fallback: opts → node config → StreamRetention.
	// The third tier guarantees expires_at is always set, so the meta
	// cleanup pass eventually fires for every channel.
	historyMetaTTL := e.historyMetaTTL(opts.HistoryMetaTTL)
	metaTTLStr := durationToIntervalString(historyMetaTTL)
	metaTTL := &metaTTLStr

	// Idempotency key — convert empty string to nil.
	var idempotencyKey *string
	var idempotencyTTL *string
	if opts.IdempotencyKey != "" {
		idempotencyKey = &opts.IdempotencyKey
		ttl := opts.IdempotentResultTTL
		if ttl == 0 {
			ttl = e.conf.IdempotentResultTTL
		}
		s := durationToIntervalString(ttl)
		idempotencyTTL = &s
	}

	// ClientInfo handling.
	var clientID, userID *string
	var connInfo, chanInfo []byte
	if opts.ClientInfo != nil {
		if opts.ClientInfo.ClientID != "" {
			clientID = &opts.ClientInfo.ClientID
		}
		if opts.ClientInfo.UserID != "" {
			userID = &opts.ClientInfo.UserID
		}
		connInfo = opts.ClientInfo.ConnInfo
		chanInfo = opts.ClientInfo.ChanInfo
	}

	numShards := e.conf.NumShards

	// Version / VersionEpoch: pointers so the SQL function sees NULL when the
	// caller didn't request versioned dedup. Zero Version also maps to NULL
	// so a bare publish can't accidentally clobber the stored baseline.
	var versionArg *int64
	var versionEpochArg *string
	if opts.Version > 0 {
		v := int64(opts.Version)
		versionArg = &v
		if opts.VersionEpoch != "" {
			versionEpochArg = &opts.VersionEpoch
		}
	}

	// Call __PREFIX__publish. Parameter order mirrors pgmapbroker's publish:
	// channel, data, tags, TTLs, version/epoch, idempotency, delta flag,
	// client info, num_shards.
	query := fmt.Sprintf(`
		SELECT out_result_id, out_channel_offset, out_epoch, out_suppressed, out_suppress_reason
		FROM %s($1, $2, $3, $4::interval, $5, $6::interval, $7, $8, $9, $10::interval, $11, $12, $13, $14, $15, $16)
	`, e.names.publish)

	var resultID *int64
	var channelOffset int64
	var epoch string
	var suppressed bool
	var suppressReason *string

	err := e.pool.QueryRow(ctx, query,
		ch,
		e.dataParam(data),
		tagsJSON,
		historyTTL,
		historySize,
		metaTTL,
		versionArg,
		versionEpochArg,
		idempotencyKey,
		idempotencyTTL,
		opts.UseDelta,
		clientID,
		userID,
		e.dataParam(connInfo),
		e.dataParam(chanInfo),
		numShards,
	).Scan(&resultID, &channelOffset, &epoch, &suppressed, &suppressReason)

	if err != nil {
		return centrifuge.PublishResult{}, fmt.Errorf("postgres stream broker: publish: %w", err)
	}

	result := centrifuge.PublishResult{
		StreamPosition: centrifuge.StreamPosition{
			Offset: uint64(channelOffset),
			Epoch:  epoch,
		},
	}
	if suppressed {
		result.Suppressed = true
		if suppressReason != nil {
			result.SuppressReason = centrifuge.SuppressReason(*suppressReason)
		}
	}

	// Contract quirk: for HistorySize<=0 || HistoryTTL<=0, the caller expects
	// an empty StreamPosition. The SQL function still wrote a row (so it's
	// delivered via the outbox) but we return zero per the Broker contract.
	if opts.HistorySize <= 0 || opts.HistoryTTL <= 0 {
		result.StreamPosition = centrifuge.StreamPosition{}
	}

	return result, nil
}

func (e *PostgresStreamBroker) historyMetaTTL(requested time.Duration) time.Duration {
	if requested != 0 {
		return requested
	}
	if ttl := e.node.Config().HistoryMetaTTL; ttl != 0 {
		return ttl
	}
	return e.conf.StreamRetention
}

// Join and leave are written to the outbox (kind=1, kind=2 rows) by the
// PresenceManager (presence.go) through the functions below, and delivered by
// the outbox poller to its event handler.

// joinLeaveArgs returns the statement writing a join or leave, and its
// arguments.
func (e *PostgresStreamBroker) joinLeaveArgs(leave bool, ch string, info *centrifuge.ClientInfo) (string, []any) {
	funcName := e.names.publishJoin
	if leave {
		funcName = e.names.publishLeave
	}
	if info == nil {
		info = &centrifuge.ClientInfo{}
	}
	return "SELECT " + funcName + "($1, $2, $3, $4, $5, $6)", []any{
		ch, info.ClientID, info.UserID, e.dataParam(info.ConnInfo), e.dataParam(info.ChanInfo), e.conf.NumShards,
	}
}

// writeJoinLeaves writes join/leaves of one channel in order, in one round
// trip and one transaction (the implicit one of a batch): all or none. Of one
// channel only: every statement locks the channel's shard, and a transaction
// locking several shards could deadlock with another.
func (e *PostgresStreamBroker) writeJoinLeaves(ctx context.Context, items []*joinLeave) error {
	if len(items) == 1 {
		query, args := e.joinLeaveArgs(items[0].leave, items[0].ch, items[0].info)
		if _, err := e.pool.Exec(ctx, query, args...); err != nil {
			return fmt.Errorf("postgres stream broker: write join/leave: %w", err)
		}
		return nil
	}
	batch := &pgx.Batch{}
	for _, it := range items {
		query, args := e.joinLeaveArgs(it.leave, it.ch, it.info)
		batch.Queue(query, args...)
	}
	// Close reads every result and returns the first error.
	if err := e.pool.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("postgres stream broker: write join/leave: %w", err)
	}
	return nil
}
