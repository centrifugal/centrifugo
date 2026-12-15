-- Schema version 2: publish, publish_join and publish_leave send the shard id
-- as the NOTIFY payload, so a notification wakes only the outbox worker of
-- that shard. Don't edit: this is version 2 as released, later changes of
-- these functions go to migrations of their own and to schema.sql.

CREATE OR REPLACE FUNCTION __PREFIX__publish(
    p_channel TEXT,
    p_data __DATA_TYPE__,
    p_tags JSONB DEFAULT NULL,
    p_history_ttl INTERVAL DEFAULT NULL,
    p_history_size INTEGER DEFAULT NULL,
    p_meta_ttl INTERVAL DEFAULT NULL,
    p_version BIGINT DEFAULT NULL,
    p_version_epoch TEXT DEFAULT NULL,
    p_idempotency_key TEXT DEFAULT NULL,
    p_idempotency_ttl INTERVAL DEFAULT NULL,
    p_use_delta BOOLEAN DEFAULT FALSE,
    p_client_id TEXT DEFAULT NULL,
    p_user_id TEXT DEFAULT NULL,
    p_conn_info __DATA_TYPE__ DEFAULT NULL,
    p_chan_info __DATA_TYPE__ DEFAULT NULL,
    p_num_shards INTEGER DEFAULT NULL
) RETURNS TABLE(
    out_result_id BIGINT,
    out_channel_offset BIGINT,
    out_epoch TEXT,
    out_suppressed BOOLEAN,
    out_suppress_reason TEXT
) AS $$
DECLARE
    v_offset BIGINT;
    v_id BIGINT;
    v_epoch TEXT;
    v_prev_data __DATA_TYPE__;
    v_shard_id INTEGER;
    v_effective_meta_ttl INTERVAL;
    v_cached_offset BIGINT;
    v_cached_epoch TEXT;
    v_current_version BIGINT;
    v_current_version_epoch TEXT;
BEGIN
    -- Auto-derive num_shards from shard_lock table when not provided.
    IF p_num_shards IS NULL THEN
        SELECT COUNT(*)::INTEGER INTO p_num_shards FROM __PREFIX__shard_lock;
    END IF;
    IF p_num_shards <= 0 THEN
        RAISE EXCEPTION 'shard_lock table is empty — run EnsureSchema first';
    END IF;

    v_shard_id := abs(hashtext(p_channel)::bigint) % p_num_shards;

    -- Per-shard serialization lock (lock order: shard → meta).
    PERFORM 1 FROM __PREFIX__shard_lock WHERE shard_id = v_shard_id FOR UPDATE;

    -- Defensive clamp: effective_meta_ttl = GREATEST(p_meta_ttl, p_history_ttl).
    -- Falls back to 7 days when neither is provided, ensuring meta always expires.
    -- A negative p_meta_ttl (e.g. interval '-1 second') disables expiration.
    v_effective_meta_ttl := GREATEST(
        COALESCE(p_meta_ttl, '0'::interval),
        COALESCE(p_history_ttl, '0'::interval)
    );
    IF v_effective_meta_ttl = '0'::interval THEN
        v_effective_meta_ttl := interval '7 days';
    END IF;

    -- Atomic insert-or-lock meta. ON CONFLICT DO UPDATE with a no-op write
    -- acquires the row lock and returns the pre-update state in a single
    -- statement, avoiding the DO NOTHING + SELECT FOR UPDATE race.
    INSERT INTO __PREFIX__meta AS m (channel, top_offset, epoch, updated_at)
    VALUES (p_channel, 0, substr(md5(random()::text || random()::text), 1, 8), NOW())
    ON CONFLICT (channel) DO UPDATE
        SET updated_at = m.updated_at
    RETURNING m.top_offset, m.epoch, m.top_version, m.top_version_epoch
    INTO v_offset, v_epoch, v_current_version, v_current_version_epoch;

    -- Idempotency check. Return the epoch the publication was committed
    -- under (stored in the idempotency row), NOT the current meta epoch —
    -- those can differ if meta was TTL-evicted and recreated between the
    -- original publish and this replay. Mirror of the Redis broker's
    -- broker_history_add_stream.lua, which stores both epoch and offset
    -- on the result key.
    IF p_idempotency_key IS NOT NULL THEN
        SELECT result_offset, result_epoch INTO v_cached_offset, v_cached_epoch
        FROM __PREFIX__idempotency
        WHERE channel = p_channel AND idempotency_key = p_idempotency_key
          AND expires_at > NOW();
        IF FOUND THEN
            RETURN QUERY SELECT NULL::BIGINT, v_cached_offset, v_cached_epoch, TRUE, 'idempotency'::TEXT;
            RETURN;
        END IF;
    END IF;

    -- Per-stream version dedup. Suppress when the caller supplied a version
    -- that isn't strictly greater than the one already stored under the same
    -- epoch. An empty p_version_epoch matches any stored epoch (callers that
    -- don't care about epoch boundaries); a non-empty p_version_epoch that
    -- differs from the stored one resets the comparison (new epoch = fresh
    -- baseline, not suppressed even with lower numeric version).
    IF p_version IS NOT NULL AND p_version > 0 AND v_current_version > 0 THEN
        IF (p_version_epoch IS NULL OR p_version_epoch = '' OR p_version_epoch = v_current_version_epoch)
           AND p_version <= v_current_version THEN
            RETURN QUERY SELECT NULL::BIGINT, v_offset, v_epoch, TRUE, 'version'::TEXT;
            RETURN;
        END IF;
    END IF;

    -- Delta lookup: fetch the most recent publication's data for this channel.
    -- Filter by epoch so a stale dead-epoch row with a higher channel_offset
    -- (e.g. old epoch was at 1000, new epoch just started at 1) doesn't get
    -- picked as the "previous" publication. Order by channel_offset (not id)
    -- so the partial index can serve it.
    IF p_use_delta THEN
        SELECT data INTO v_prev_data
        FROM __STREAM_TABLE__
        WHERE channel = p_channel AND epoch = v_epoch AND kind = 0
        ORDER BY channel_offset DESC LIMIT 1;
    END IF;

    -- Increment offset + refresh meta TTLs and HistorySize. The COALESCE
    -- pattern preserves existing values when the parameter is NULL. Version
    -- fields advance only when the caller supplied a version: a bare publish
    -- must not clobber the stored version baseline (otherwise a non-versioned
    -- publish after versioned ones would erase dedup protection).
    UPDATE __PREFIX__meta AS m
       SET top_offset = m.top_offset + 1,
           history_ttl = COALESCE(p_history_ttl, m.history_ttl),
           history_size = COALESCE(p_history_size, m.history_size),
           top_version = CASE
               WHEN p_version IS NOT NULL AND p_version > 0 THEN p_version
               ELSE m.top_version
           END,
           top_version_epoch = CASE
               WHEN p_version IS NOT NULL AND p_version > 0
                    THEN COALESCE(p_version_epoch, m.top_version_epoch)
               ELSE m.top_version_epoch
           END,
           expires_at = CASE
               WHEN v_effective_meta_ttl < '0'::interval THEN 'infinity'::timestamptz
               ELSE NOW() + v_effective_meta_ttl
           END,
           updated_at = NOW()
     WHERE m.channel = p_channel
    RETURNING m.top_offset INTO v_offset;

    -- Insert the stream row. created_at defaults to NOW() so partition
    -- routing picks today's partition automatically.
    INSERT INTO __STREAM_TABLE__ (
        channel, channel_offset, epoch, kind, data, tags,
        client_id, user_id, conn_info, chan_info, prev_data, shard_id
    ) VALUES (
        p_channel, v_offset, v_epoch, 0, p_data, p_tags,
        p_client_id, p_user_id, p_conn_info, p_chan_info, v_prev_data, v_shard_id
    ) RETURNING id INTO v_id;

    -- Save idempotency result for replay. Persist the epoch alongside the
    -- offset so replays return the (offset, epoch) tuple this publish
    -- committed under, not whatever epoch happens to live in meta at replay
    -- time. See the idempotency check above for the failure mode this
    -- prevents.
    IF p_idempotency_key IS NOT NULL THEN
        INSERT INTO __PREFIX__idempotency (channel, idempotency_key, result_offset, result_epoch, result_id, expires_at)
        VALUES (p_channel, p_idempotency_key, v_offset, v_epoch, v_id, NOW() + COALESCE(p_idempotency_ttl, INTERVAL '5 minutes'))
        ON CONFLICT (channel, idempotency_key) DO NOTHING;
    END IF;

    -- Wake up the outbox worker of this shard: the payload is the shard id.
    PERFORM pg_notify('__PREFIX__notify', v_shard_id::text);

    RETURN QUERY SELECT v_id, v_offset, v_epoch, FALSE, NULL::TEXT;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION __PREFIX__publish_join(
    p_channel TEXT,
    p_client_id TEXT,
    p_user_id TEXT,
    p_conn_info __DATA_TYPE__ DEFAULT NULL,
    p_chan_info __DATA_TYPE__ DEFAULT NULL,
    p_num_shards INTEGER DEFAULT NULL
) RETURNS BIGINT AS $$
DECLARE
    v_id BIGINT;
    v_shard_id INTEGER;
BEGIN
    IF p_num_shards IS NULL THEN
        SELECT COUNT(*)::INTEGER INTO p_num_shards FROM __PREFIX__shard_lock;
    END IF;
    v_shard_id := abs(hashtext(p_channel)::bigint) % p_num_shards;

    -- Acquire shard lock so this insert serializes with publications on the
    -- same shard. Without this, the join's id could be committed before an
    -- in-progress publication's id, causing the outbox worker to advance
    -- past the in-progress row.
    PERFORM 1 FROM __PREFIX__shard_lock WHERE shard_id = v_shard_id FOR UPDATE;

    INSERT INTO __STREAM_TABLE__ (
        channel, channel_offset, kind, client_id, user_id, conn_info, chan_info, shard_id
    ) VALUES (
        p_channel, 0, 1, p_client_id, p_user_id, p_conn_info, p_chan_info, v_shard_id
    ) RETURNING id INTO v_id;

    PERFORM pg_notify('__PREFIX__notify', v_shard_id::text);
    RETURN v_id;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION __PREFIX__publish_leave(
    p_channel TEXT,
    p_client_id TEXT,
    p_user_id TEXT,
    p_conn_info __DATA_TYPE__ DEFAULT NULL,
    p_chan_info __DATA_TYPE__ DEFAULT NULL,
    p_num_shards INTEGER DEFAULT NULL
) RETURNS BIGINT AS $$
DECLARE
    v_id BIGINT;
    v_shard_id INTEGER;
BEGIN
    IF p_num_shards IS NULL THEN
        SELECT COUNT(*)::INTEGER INTO p_num_shards FROM __PREFIX__shard_lock;
    END IF;
    v_shard_id := abs(hashtext(p_channel)::bigint) % p_num_shards;

    PERFORM 1 FROM __PREFIX__shard_lock WHERE shard_id = v_shard_id FOR UPDATE;

    INSERT INTO __STREAM_TABLE__ (
        channel, channel_offset, kind, client_id, user_id, conn_info, chan_info, shard_id
    ) VALUES (
        p_channel, 0, 2, p_client_id, p_user_id, p_conn_info, p_chan_info, v_shard_id
    ) RETURNING id INTO v_id;

    PERFORM pg_notify('__PREFIX__notify', v_shard_id::text);
    RETURN v_id;
END;
$$ LANGUAGE plpgsql;
