package serve

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
)

// TestToWireKickOutcome covers the dashboard kick-outcome badge projection:
// the wire Process carries the kind only when the recorded outcome belongs to
// the kick the agent was last delivered.
func TestToWireKickOutcome(t *testing.T) {
	kickAt := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	older := kickAt.Add(-time.Hour)

	cases := []struct {
		name string
		p    crux.Process
		want string
	}{
		{
			name: "never kicked",
			p:    crux.Process{Name: "a"},
			want: "",
		},
		{
			name: "outcome for the current kick",
			p: crux.Process{
				Name:        "a",
				LastKick:    &kickAt,
				KickOutcome: crux.KickOutcome{Kind: crux.KickOutcomeQuestion, KickAt: kickAt},
			},
			want: crux.KickOutcomeQuestion,
		},
		{
			name: "stale outcome from an earlier kick",
			p: crux.Process{
				Name:        "a",
				LastKick:    &kickAt,
				KickOutcome: crux.KickOutcome{Kind: crux.KickOutcomeNoOp, KickAt: older},
			},
			want: "",
		},
		{
			name: "outcome not classified yet",
			p: crux.Process{
				Name:        "a",
				LastKick:    &kickAt,
				KickOutcome: crux.KickOutcome{KickAt: kickAt},
			},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := toWire(&tc.p).KickOutcome; got != tc.want {
				t.Fatalf("toWire KickOutcome = %q, want %q", got, tc.want)
			}
		})
	}
}
