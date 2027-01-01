package main

import (
	"errors"
	"reflect"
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

// kickMessageAgents renders the agent names the quota hold's "withheld" log
// attribute always carried: one per withheld message, order and duplicates
// kept (hivecommons/hive#29406 moved the gate's list from names to messages
// so a withheld kick's refs survive the gate).
func TestKickMessageAgents(t *testing.T) {
	msgs := []scheduler.KickMessage{
		{Agent: "healthy", Message: "a"},
		{Agent: "held", Message: "review"},
		{Agent: "held", Message: "gov"},
	}
	if got := kickMessageAgents(msgs); !reflect.DeepEqual(got, []string{"healthy", "held", "held"}) {
		t.Fatalf("kickMessageAgents = %v, want [healthy held held]", got)
	}
	if got := kickMessageAgents(nil); got == nil || len(got) != 0 {
		t.Fatalf("kickMessageAgents(nil) = %v, want an empty non-nil slice", got)
	}
}
