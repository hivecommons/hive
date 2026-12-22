package config

import (
	"testing"
	"time"
)

// ProducerDrainActive is what every producer gate reads
// (hivecommons/hive#26131): engaged, and not past the deadline.
func TestProducerDrainActive(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Second)

	cases := []struct {
		name string
		hold ProducerHoldConfig
		want bool
	}{
		{"off", ProducerHoldConfig{}, false},
		{"off with a stale deadline", ProducerHoldConfig{Until: &future}, false},
		{"engaged, no deadline", ProducerHoldConfig{Engaged: true}, true},
		{"engaged, deadline ahead", ProducerHoldConfig{Engaged: true, Until: &future}, true},
		{"engaged, deadline passed", ProducerHoldConfig{Engaged: true, Until: &past}, false},
		{"engaged, deadline is this instant", ProducerHoldConfig{Engaged: true, Until: &now}, false},
	}
	for _, tc := range cases {
		g := GovernorConfig{ProducerHold: tc.hold}
		if got := g.ProducerDrainActive(now); got != tc.want {
			t.Errorf("%s: ProducerDrainActive = %v, want %v", tc.name, got, tc.want)
		}
	}
}
