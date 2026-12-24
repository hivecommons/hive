package github

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func TestFilingAssignmentIsNotAClaim(t *testing.T) {
	filed := time.Date(2026, 12, 23, 13, 19, 55, 0, time.UTC)
	issue := &gh.Issue{User: &gh.User{Login: gh.Ptr("owner")}, CreatedAt: &gh.Timestamp{Time: filed}}
	for name, tc := range map[string]struct {
		login, actor string
		after        time.Duration
		filing       bool
	}{
		"the author, two seconds after filing": {"owner", "Owner", 2 * time.Second, true},
		"an agent under the author's login":    {"owner", "owner", 172 * time.Second, true},
		"the author, an hour later":            {"owner", "owner", time.Hour, false},
		"the author assigns somebody else":     {"bob", "owner", 2 * time.Second, false},
		"somebody else assigns the author":     {"owner", "bob", 2 * time.Second, false},
	} {
		if got := filingAssignment(issue, tc.login, claimEvent{actor: tc.actor, at: filed.Add(tc.after)}); got != tc.filing {
			t.Errorf("%s: filing = %v, want %v", name, got, tc.filing)
		}
	}
}
