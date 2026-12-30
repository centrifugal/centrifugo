-- Schema version 3: remove_history marks publications as removed (kind = 3)
-- instead of deleting them, so that outbox workers still deliver those they
-- have not read yet. Don't edit: this is version 3 as released, later changes
-- of this function go to migrations of their own and to schema.sql.

CREATE OR REPLACE FUNCTION __PREFIX__remove_history(
    p_channel TEXT,
    p_num_shards INTEGER DEFAULT NULL
) RETURNS VOID AS $$
DECLARE
    v_shard_id INTEGER;
BEGIN
    IF p_num_shards IS NULL THEN
        SELECT COUNT(*)::INTEGER INTO p_num_shards FROM __PREFIX__shard_lock;
    END IF;
    v_shard_id := abs(hashtext(p_channel)::bigint) % p_num_shards;

    PERFORM 1 FROM __PREFIX__shard_lock WHERE shard_id = v_shard_id FOR UPDATE;

    UPDATE __STREAM_TABLE__ SET kind = 3 WHERE channel = p_channel AND kind = 0;
    -- Note: meta epoch is NOT reset — matches Redis broker behavior. Joins
    -- and leaves (kind=1/2) are also kept and age out via partition retention.
END;
$$ LANGUAGE plpgsql;
