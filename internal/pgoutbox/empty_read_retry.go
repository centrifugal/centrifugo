package pgoutbox

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// emptyReadRetry paces the reads after a notification when the rows may not
// be readable yet: a worker reading from a replica is woken when the row
// commits on the primary, and the replica may not have replayed it. After a
// notification, a read which finds nothing is retried after first, then after
// twice the previous delay, until the delays of the series would add up to
// more than limit; then the worker waits for its poll interval as usual. A new
// notification starts a new series, and so do rows found while one runs:
// notifications of one shard coalesce into a single wakeup, so the replica may
// have replayed only the first of several notified rows.
type emptyReadRetry struct {
	first time.Duration // 0 disables the retries
	limit time.Duration // total of the delays in one series
	next  time.Duration // the next delay; 0 when no series runs
	spent time.Duration // total of the delays waited in this series
}

// notified starts a new series.
func (r *emptyReadRetry) notified() {
	if r.first > 0 {
		r.next, r.spent = r.first, 0
	}
}

// found starts the running series over: a read found rows, and more notified
// rows may still be on their way to the replica. Without a running series
// (rows found by a regular poll) it does nothing.
func (r *emptyReadRetry) found() {
	if r.next > 0 {
		r.next, r.spent = r.first, 0
	}
}

// idleWait returns how long to wait before the next read: the next delay of
// a running series, otherwise poll.
func (r *emptyReadRetry) idleWait(poll time.Duration) time.Duration {
	if r.next > 0 {
		return r.next
	}
	return poll
}

// waited moves the series on after a wait which ended without a
// notification.
func (r *emptyReadRetry) waited() {
	if r.next == 0 {
		return
	}
	r.spent += r.next
	r.next *= 2
	if r.spent+r.next > r.limit {
		r.next = 0
	}
}

// ReplicaEmptyReadRetryDelay is the EmptyReadRetryDelay of workers reading
// from a replica: replication lag is usually a few milliseconds, so the
// retries start small and the doubling covers longer lags in a few reads.
const ReplicaEmptyReadRetryDelay = time.Millisecond

// EmptyReadRetryDelayFor returns the EmptyReadRetryDelay of a worker reading
// from pool, where primary is the pool writes go to.
func EmptyReadRetryDelayFor(pool, primary *pgxpool.Pool) time.Duration {
	if pool != primary {
		return ReplicaEmptyReadRetryDelay
	}
	return 0
}
