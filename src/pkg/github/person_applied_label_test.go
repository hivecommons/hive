package github

import (
	"context"
	"testing"
	"time"
)

// PersonAppliedLabel (hivecommons/hive#27407) names the park label a person
// put on an item, so the adoption lane can honour it while leaving the
// hive's own `needs-human` parks alone.
func TestPersonAppliedLabel(t *testing.T) {
	const hiveBot = "hive[bot]"
	base := time.Now().Add(-time.Hour)
	cases := []struct {
		name   string
		events []unparkWireTimelineEvent
		status int
		labels []string
		want   string
	}{
		{"person's needs-human", []unparkWireTimelineEvent{labeledAt(1, "owner", "needs-human", base)}, 0, []string{"needs-human"}, "needs-human"},
		{"person's do-not-merge sublabel", []unparkWireTimelineEvent{labeledAt(1, "owner", "do-not-merge/blocked", base)}, 0, []string{"do-not-merge/blocked"}, "do-not-merge/blocked"},
		{"hive's own label", []unparkWireTimelineEvent{labeledAt(1, hiveBot, "needs-human", base)}, 0, []string{"needs-human"}, ""},
		{"person re-added after the hive", []unparkWireTimelineEvent{labeledAt(1, hiveBot, "needs-human", base), labeledAt(2, "owner", "needs-human", base.Add(time.Minute))}, 0, []string{"needs-human"}, "needs-human"},
		{"hive re-added after a person", []unparkWireTimelineEvent{labeledAt(1, "owner", "needs-human", base), labeledAt(2, hiveBot, "needs-human", base.Add(time.Minute))}, 0, []string{"needs-human"}, ""},
		{"first of several", []unparkWireTimelineEvent{labeledAt(1, hiveBot, "needs-human", base), labeledAt(2, "owner", "do-not-merge/blocked", base)}, 0, []string{"needs-human", "do-not-merge/blocked"}, "do-not-merge/blocked"},
		{"unlabeled events do not count", []unparkWireTimelineEvent{unlabeledAt(1, "owner", "needs-human", base)}, 0, []string{"needs-human"}, ""},
		{"no labeled event for the label", []unparkWireTimelineEvent{labeledAt(1, "owner", "hold", base)}, 0, []string{"needs-human"}, "needs-human"},
		{"label not asked about", []unparkWireTimelineEvent{labeledAt(1, "owner", "needs-human", base)}, 0, []string{"do-not-merge/blocked"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, rec := newUnparkServer(t, "org", "repo", nil, nil)
			rec.timelines = map[int][]unparkWireTimelineEvent{7: tc.events}
			rec.timelineStatus = tc.status
			c := newTestClient(t, server, "org", []string{"repo"})
			c.SetAppBotLogin(hiveBot)
			got, err := c.PersonAppliedLabel(context.Background(), "org/repo", 7, tc.labels)
			if tc.status != 0 {
				if err == nil {
					t.Fatalf("no error on an unreadable timeline (got %q)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("PersonAppliedLabel: %v", err)
			}
			if got != tc.want {
				t.Fatalf("PersonAppliedLabel = %q, want %q", got, tc.want)
			}
		})
	}
}
