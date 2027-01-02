package main

import (
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/scheduler"
)

// Tests for the governor-side kick-failover decision
// (hivecommons/hive#29406).

// A healthy-but-occupied lane is not down: a shared-pool busy bounce and a
// benign start race retry next cycle and must not fail the lane over. Every
// other delivery failure is a kick whose work dies with it.
func TestKickDeliveryFailoverReason(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no error", nil, ""},
		{"shared pool busy", errors.New("shared session pool is busy"), ""},
		{"already running", errors.New("agent already running"), ""},
		{"launch in progress", errors.New("launch already in progress"), ""},
		{"send failed", errors.New("send failed: pane closed"), "kick delivery failed: send failed: pane closed"},
		{"start failed", errors.New("start stopped agent: exit status 1"), "kick delivery failed: start stopped agent: exit status 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := kickDeliveryFailoverReason(tc.err); got != tc.want {
				t.Fatalf("kickDeliveryFailoverReason(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// offerFailedKickWork must be safe with no dashboard (an embedded hive) for
// both a real failure and an occupied lane, and must route nothing for an
// occupied lane: the offer is the down-lane trigger's, not the busy pool's.
func TestOfferFailedKickWork(t *testing.T) {
	// vacuous: nil-dashboard no-panic smoke check; the observable offer (the
	// standby task handed to a clanker) needs a live dashboard Server and is
	// asserted in pkg/dashboard's contribute_kick_failover_test.go, and the
	// occupied-lane decision itself in TestKickDeliveryFailoverReason above.
	msg := scheduler.KickMessage{Agent: "scanner", IssueRefs: []string{"hivecommons/hive#1"}}
	offerFailedKickWork(nil, msg, errors.New("send failed: pane closed"))
	offerFailedKickWork(nil, msg, errors.New("shared session pool is busy"))
	offerFailedKickWork(nil, msg, nil)
}
