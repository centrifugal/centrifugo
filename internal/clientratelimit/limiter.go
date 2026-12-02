// Package clientratelimit limits the rate of commands per connection, as
// configured by client.rate_limit: the total limit of client_command and the
// action taken over it.
package clientratelimit

import (
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/centrifugal/centrifuge"
	"github.com/centrifugal/protocol"
)

// storageKey is the key of a connection's limit state in its storage.
const storageKey = "client_rate_limit"

// subRefreshTypeUntrack is SubRefreshRequest.Type for an untrack request. The
// same frame carries sub refresh (0), track (1) and untrack (2).
const subRefreshTypeUntrack = 2

// monoStart anchors the monotonic clock: time.Since reads it, so a wall clock
// step can neither refill buckets nor lock connections out.
var monoStart = time.Now()

func monoNow() int64 {
	return int64(time.Since(monoStart))
}

// bucket is one configured bucket, as GCRA parameters: the time one token takes
// to refill, and the time the whole bucket does.
type bucket struct {
	emission  int64
	tolerance int64
}

// Limiter applies client.rate_limit.client_command.total to every connection.
//
// Each bucket of a connection is a single timestamp (GCRA, the generic cell
// rate algorithm): the time at which it would be full again. It makes exactly
// the decisions of a token bucket holding rate tokens and refilled at rate per
// interval, starting full. The timestamps live in the connection's storage and
// go away with the connection.
type Limiter struct {
	buckets    []bucket
	disconnect bool
}

// New returns the limiter configured by cfg, or nil when client_command or its
// total limit is not enabled or has no buckets.
func New(cfg configtypes.RateLimit) *Limiter {
	total := cfg.ClientCommand.Total
	if !cfg.ClientCommand.Enabled || !total.Enabled || len(total.Buckets) == 0 {
		return nil
	}
	l := &Limiter{disconnect: total.Disconnects(cfg.Action)}
	for _, b := range total.Buckets {
		emission := int64(b.Interval.ToDuration()) / b.Rate
		if emission < 1 {
			emission = 1
		}
		l.buckets = append(l.buckets, bucket{emission: emission, tolerance: emission * b.Rate})
	}
	return l
}

// state is a connection's: the time at which each bucket is full again.
type state struct {
	tats []int64
}

// take takes a token from every bucket at monotonic time now, or from none
// when one of them is empty.
func (s *state) take(buckets []bucket, now int64) bool {
	for i, b := range buckets {
		if max(s.tats[i], now)+b.emission-now > b.tolerance {
			return false
		}
	}
	for i, b := range buckets {
		s.tats[i] = max(s.tats[i], now) + b.emission
	}
	return true
}

// OnCommandRead is a centrifuge.CommandReadHandler counting every command of
// a connection against the total limit, except connect and send. Centrifugo
// does not support send: centrifuge disconnects a client sending it with
// DisconnectNotAvailable, which tells it not to reconnect.
//
// A command over the limit gets ErrorTooManyRequests, or with the disconnect
// action closes the connection with DisconnectTooManyRequests.
//
// Unsubscribe and untrack are never rejected: an error reply to unsubscribe
// makes client SDKs reconnect, and a rejected untrack leaves the server sending
// what the client dropped. Over a limit which rejects they are completed; over
// one which disconnects they disconnect too, as a disconnect leaves no state to
// get wrong.
func (l *Limiter) OnCommandRead(c *centrifuge.Client, e centrifuge.CommandReadEvent) error {
	cmd := e.Command
	if cmd == nil || cmd.Connect != nil || cmd.Send != nil {
		return nil
	}
	if l.allow(c) {
		return nil
	}
	if l.disconnect {
		return centrifuge.DisconnectTooManyRequests
	}
	if neverRejected(cmd) {
		return nil
	}
	return centrifuge.ErrorTooManyRequests
}

// allow takes from the connection's buckets. The time is read once its
// storage is locked: commands of one connection read concurrently (over the
// emulation transport) are then decided in the order of their times.
func (l *Limiter) allow(c *centrifuge.Client) bool {
	storage, release := c.AcquireStorage()
	now := monoNow()
	s, ok := storage[storageKey].(*state)
	if !ok {
		s = &state{tats: make([]int64, len(l.buckets))}
		storage[storageKey] = s
	}
	allowed := s.take(l.buckets, now)
	release(storage)
	return allowed
}

func neverRejected(cmd *protocol.Command) bool {
	return cmd.Unsubscribe != nil || (cmd.SubRefresh != nil && cmd.SubRefresh.Type == subRefreshTypeUntrack)
}
