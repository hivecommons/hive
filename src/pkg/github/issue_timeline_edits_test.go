package github

import (
	"testing"
	"time"
)

func TestIssueTimelineSince_PreservesCommentUpdateWithoutChangingCreation(t *testing.T) {
	fake := newIssueStageServer(t)
	comment := timelineEvent("commented", "hive[bot]", "Bot",
		VerificationMarker(VerificationVerdictPartial, 21), "2026-11-19T04:00:00Z")
	comment["updated_at"] = "2026-11-19T07:00:00Z"
	fake.mu.Lock()
	fake.timelines = map[int][]map[string]any{7: {comment}}
	fake.mu.Unlock()
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	created := time.Date(2026, 11, 19, 4, 0, 0, 0, time.UTC)
	updated := created.Add(3 * time.Hour)
	got, err := c.IssueTimelineSince(t.Context(), "acme/widgets", 7, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].At.Equal(created) || !got[0].UpdatedAt.Equal(updated) {
		t.Fatalf("events=%+v, want creation=%s update=%s", got, created, updated)
	}
	filtered, err := c.IssueTimelineSince(t.Context(), "acme/widgets", 7, created.Add(time.Minute))
	if err != nil || len(filtered) != 0 {
		t.Fatalf("an edit must not change the creation-based since filter: events=%+v error=%v", filtered, err)
	}
}
