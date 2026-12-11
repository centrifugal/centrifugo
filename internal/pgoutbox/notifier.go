package pgoutbox

// Notifier wakes outbox workers when a notification arrives. It holds one
// buffered wakeup channel per Worker and signals all of them: a NOTIFY does
// not say which shard the new rows belong to, and a worker only reads its
// own shards, so a channel shared between workers would wake one of them at
// random and leave the owner of the rows waiting for its PollInterval.
//
// A nil *Notifier is valid and means "no wakeup signal": C returns a nil
// channel, which a Worker treats as inert.
type Notifier struct {
	chs []chan struct{}
}

// NewNotifier returns a Notifier for the given number of workers.
func NewNotifier(workers int) *Notifier {
	chs := make([]chan struct{}, workers)
	for i := range chs {
		chs[i] = make(chan struct{}, 1)
	}
	return &Notifier{chs: chs}
}

// C returns the wakeup channel of the worker with the given index, for
// Worker.NotifyCh.
func (n *Notifier) C(worker int) <-chan struct{} {
	if n == nil {
		return nil
	}
	return n.chs[worker]
}

// Notify wakes every worker. Sends are non-blocking: a worker whose channel
// already holds a signal is about to wake anyway, so the signal is dropped
// for it. The receiver only needs to know "wake up", not "how many times".
func (n *Notifier) Notify() {
	if n == nil {
		return
	}
	for _, ch := range n.chs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
