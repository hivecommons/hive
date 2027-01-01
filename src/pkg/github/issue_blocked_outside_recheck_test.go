package github

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// setBlockedOutsideRecheckForTest installs every and puts back what was there.
func setBlockedOutsideRecheckForTest(t *testing.T, every time.Duration) {
	t.Helper()
	prev := blockedOutsideRecheckEvery.Load()
	SetBlockedOutsideRecheck(func() time.Duration { return every })
	t.Cleanup(func() { blockedOutsideRecheckEvery.Store(prev) })
}

func outsideWaitComment(at time.Time, body string) *gh.IssueComment {
	return &gh.IssueComment{Body: gh.Ptr(body), CreatedAt: &gh.Timestamp{Time: at}}
}

// A wait for an outside event is looked at again at least every
// hub.blocked_recheck (hivecommons/hive#29179).
func TestOutsideEventWaitRecheckIsBounded(t *testing.T) {
	const every = 72 * time.Hour
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })
	reported := now.Add(-100 * time.Hour)
	soon, far := reported.Add(time.Hour), reported.Add(14*24*time.Hour)
	marker := func(asked time.Time) *gh.IssueComment {
		return outsideWaitComment(reported, BlockedOutsideEventMarker("a slow spell", asked))
	}
	looked := now.Add(-20 * time.Hour)
	noteBy := func(login string, at time.Time) *gh.IssueComment {
		cm := outsideWaitComment(at, blockedDeadlineNote(at.Format(time.RFC3339)))
		cm.User = &gh.User{Login: gh.Ptr(login)}
		return cm
	}
	const hiveLogin = "test-hive[bot]"
	note := func(at time.Time) *gh.IssueComment { return noteBy(hiveLogin, at) }
	c := &Client{appBotLogin: hiveLogin}
	for _, tc := range []struct {
		name     string
		every    time.Duration
		comments []*gh.IssueComment
		want     time.Time
	}{
		{"no date", every, []*gh.IssueComment{marker(time.Time{})}, reported.Add(every)},
		{"a date weeks away", every, []*gh.IssueComment{marker(far)}, reported.Add(every)},
		{"a date before the limit", every, []*gh.IssueComment{marker(soon)}, soon},
		{"looked at since, still the same marker", every, []*gh.IssueComment{marker(soon), note(looked)}, looked.Add(every)},
		{"a note that names a later time counts for nothing", every, []*gh.IssueComment{marker(soon), note(far)}, soon},
		{"a note somebody else wrote counts for nothing", every, []*gh.IssueComment{marker(soon), noteBy("mallory", looked)}, soon},
		{"switched off, no date", 0, []*gh.IssueComment{marker(time.Time{})}, time.Time{}},
		{"switched off, a date", 0, []*gh.IssueComment{marker(far)}, far},
		{"no time on the comment", every, []*gh.IssueComment{{Body: gh.Ptr(BlockedOutsideEventMarker("a slow spell", far))}}, far},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setBlockedOutsideRecheckForTest(t, tc.every)
			reason, got, ok := c.outsideEventWait(tc.comments, 0)
			if !ok || reason != "a slow spell" || !got.Equal(tc.want) {
				t.Fatalf("wait = %q, %v, %v, want a recheck at %v", reason, got, ok, tc.want)
			}
		})
	}
	setBlockedOutsideRecheckForTest(t, every)
	if _, _, ok := c.outsideEventWait([]*gh.IssueComment{outsideWaitComment(reported, "no marker")}, 0); ok {
		t.Fatal("a comment without the marker was read as a wait")
	}
	notBefore := outsideWaitComment(reported, BlockedOutsideEventMarker("owner: not before 2027-01-14", far))
	if _, got, ok := c.outsideEventWait([]*gh.IssueComment{notBefore}, 0); !ok || !got.Equal(far) {
		t.Fatalf("not-before date = %v, %v, want %v", got, ok, far)
	}
	ownerClient := &Client{appBotLogin: hiveLogin}
	ownerClient.SetExternalVerdictOwnerFunc(func(login string) bool { return login == "owner" })
	ownerComment := marker(far)
	ownerComment.User = &gh.User{Login: gh.Ptr("owner")}
	if _, got, ok := ownerClient.outsideEventWait([]*gh.IssueComment{ownerComment}, 0); !ok || !got.Equal(far) {
		t.Fatalf("owner-authored date = %v, %v, want %v", got, ok, far)
	}
	// A hive that cannot name an account of its own — nothing configured,
	// and its GET /user failed within the retry window (#27558) — reads
	// every author's, so its look-note counts for nothing and the marker's
	// own date stands. The failed lookup is cached so the bare client never
	// reaches the network (or a nil inner client) resolving one.
	noIdentity := &Client{selfLoginFailedAt: time.Now()}
	if _, got, ok := noIdentity.outsideEventWait([]*gh.IssueComment{marker(soon), note(looked)}, 0); !ok || !got.Equal(soon) {
		t.Fatalf("no-identity hive wait = %v, %v, want %v (look-note ignored)", got, ok, soon)
	}
}
