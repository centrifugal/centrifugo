package pgoutbox

import "strconv"

// Notifier routes LISTEN/NOTIFY wakeups to outbox workers. It holds one
// buffered wakeup channel per shard: the worker of shard i waits on C(i).
//
// Each worker reads only its own shard, so a wakeup channel shared between
// workers would wake one of them at random and leave the worker owning the
// new rows waiting for its PollInterval. The SQL functions that insert rows
// therefore send the shard id as the NOTIFY payload, and Notify wakes only
// that shard's worker. A payload that is not a shard id of this Notifier
// (an empty payload from functions created by an older schema version, or a
// shard id from a node configured with more shards) wakes every worker, so
// no row waits for the poll interval.
//
// A nil *Notifier is valid and means "no wakeup signal": C returns a nil
// channel, which a Worker treats as inert.
type Notifier struct {
	chs []chan struct{}
}

// NewNotifier returns a Notifier for shards [0, numShards).
func NewNotifier(numShards int) *Notifier {
	chs := make([]chan struct{}, numShards)
	for i := range chs {
		chs[i] = make(chan struct{}, 1)
	}
	return &Notifier{chs: chs}
}

// C returns the wakeup channel of the given shard's worker, for
// Worker.NotifyCh.
func (n *Notifier) C(shard int) <-chan struct{} {
	if n == nil {
		return nil
	}
	return n.chs[shard]
}

// Notify wakes the worker of the shard named by payload, or every worker
// when payload does not name one of the shards.
//
// Sends are non-blocking: a worker whose channel already holds a signal is
// about to wake anyway, so the signal is dropped for it. The receiver only
// needs to know "wake up", not "how many times".
func (n *Notifier) Notify(payload string) {
	if n == nil {
		return
	}
	if shard, err := strconv.Atoi(payload); err == nil && shard >= 0 && shard < len(n.chs) {
		wake(n.chs[shard])
		return
	}
	for _, ch := range n.chs {
		wake(ch)
	}
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
