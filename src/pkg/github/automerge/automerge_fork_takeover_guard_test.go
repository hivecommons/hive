package automerge

import (
	"context"
	"strings"
	"testing"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#29176: the sentinel label is also a configured hold label, so
// the note blamed a hold that was never on the pull request.
func TestForkTakeoverGuardNamesTheFlagNotAHold(t *testing.T) {
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, "")
	client.SetHoldLabels([]string{defaultSentinelLabel, "hive-pause/oke-11"})
	e := New(client, Options{})
	for _, tc := range []struct {
		labels []string
		want   ForkTakeoverGuard
	}{
		{[]string{defaultSentinelLabel}, ForkTakeoverSentinel},
		{[]string{"hive-pause/oke-11"}, ForkTakeoverHeld},
		{[]string{defaultSentinelLabel, "hold"}, ForkTakeoverSentinel},
		{[]string{"bug"}, ""},
	} {
		got := e.forkTakeoverFacts(context.Background(), forkUpdateObs("conflicting", tc.labels...), false).Refusal()
		if got != tc.want {
			t.Errorf("labels %v: guard = %q, want %q", tc.labels, got, tc.want)
		}
	}
	if words := ForkTakeoverSentinel.Words(); !strings.Contains(words, "security flag") || strings.Contains(words, "hold") {
		t.Errorf("the flag is worded %q", words)
	}
}
