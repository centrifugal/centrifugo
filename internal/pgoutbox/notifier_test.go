package pgoutbox

import (
	"testing"
)

// signalled reports which of the notifier's channels hold a wakeup signal,
// draining them.
func signalled(n *Notifier) []bool {
	out := make([]bool, len(n.chs))
	for i, ch := range n.chs {
		select {
		case <-ch:
			out[i] = true
		default:
		}
	}
	return out
}

func TestNotifier_ShardPayloadWakesOnlyThatShard(t *testing.T) {
	n := NewNotifier(4)
	n.Notify("2")
	got := signalled(n)
	want := []bool{false, false, true, false}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("payload \"2\": signalled %v, want %v", got, want)
		}
	}
}

// A payload that does not name a shard of this notifier must wake every
// worker: an empty payload comes from functions created by an older schema
// version, which don't say the shard.
func TestNotifier_OtherPayloadWakesEveryShard(t *testing.T) {
	for _, payload := range []string{"", "4", "-1", "x", " 1"} {
		n := NewNotifier(4)
		n.Notify(payload)
		for i, ok := range signalled(n) {
			if !ok {
				t.Fatalf("payload %q: shard %d not woken", payload, i)
			}
		}
	}
}

func TestNotifier_NotifyDoesNotBlock(t *testing.T) {
	n := NewNotifier(2)
	for i := 0; i < 10; i++ {
		n.Notify("0") // nobody receives
		n.Notify("")
	}
	for i, ok := range signalled(n) {
		if !ok {
			t.Fatalf("shard %d not woken", i)
		}
	}
}

func TestNotifier_NilIsInert(t *testing.T) {
	var n *Notifier
	if ch := n.C(0); ch != nil {
		t.Fatalf("nil Notifier returned a non-nil channel")
	}
	n.Notify("0") // must not panic
	n.Notify("")
}
