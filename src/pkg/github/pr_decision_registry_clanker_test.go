package github

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28309: opened by a login that runs a relay, with no
// author/<kind> label. Both ways of sending it back refused it. The registry
// half demands the profile has proven it owns the login (GitHubVerifiedAt):
// registration alone is self-asserted, so it must not make a person's PR
// a clanker's. A maintainer's typed /hive note is recorded either way
// (hivecommons/hive#29138); only the reply and the dashboard's send back tell
// them apart.
func TestADirectionReachesAClankerKnownFromTheRegistry(t *testing.T) {
	verified := func(login string) bool { return login == "relayer" }
	for _, tc := range []struct {
		name     string
		author   string
		labels   []string
		verified func(login string) bool
		want     bool
	}{
		{"a relay whose profile proved its login", "relayer", nil, verified, true},
		{"a registered login that never proved it owns the account", "relayer", nil, nil, false},
		{"the registry against an author/human label", "relayer", []string{"author/human"}, verified, false},
		{"nobody the hive knows", "someone", nil, verified, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(79, tc.author, append([]string{PRNeedsDecisionStageLabel}, tc.labels...), humanComment(70, "maintainer", "/hive note update the two documents"))
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"maintainer": "write"})
			c.SetRelayKnownFunc(func(login string) bool { return login == "relayer" })
			c.SetRelayVerifiedFunc(tc.verified)
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")})
			if err != nil {
				t.Fatal(err)
			}
			req, ok := store.For("org/repo", 79, liveDecisionHead)
			if !ok || len(result.PRDecisions) != 1 || req.IsApproval() || req.Body != "update the two documents" {
				t.Fatalf("/hive note recorded %+v (%v), want the note; result %+v", req, ok, result)
			}
			if posted := strings.Join(rec.posted[79], "\n"); !strings.Contains(posted, "Direction recorded by") || strings.Contains(posted, "'s hive") != tc.want {
				t.Fatalf("reply = %q", posted)
			}
			_, err = c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", 79, "maintainer", "update the two documents", review.NewHumanChangeRequests(""))
			if errors.Is(err, ErrPullRequestNotHiveAuthored) == tc.want {
				t.Fatalf("send back: err = %v, want accepted = %v", err, tc.want)
			}
		})
	}
}

// GitHub refuses an author's review of their own pull request, so the refusal
// does not send them there.
func TestTheRefusalDoesNotAdviseAReviewOfYourOwnPullRequest(t *testing.T) {
	own, other := renderPRDecisionNotHiveAuthoredReply(liveDecisionHead, true), renderPRDecisionNotHiveAuthoredReply(liveDecisionHead, false)
	if strings.Contains(own, "**changes requested**") || strings.Contains(own, "**Approve**") || !strings.Contains(own, "push the change to its branch") {
		t.Fatalf("own = %q", own)
	}
	if !strings.Contains(other, "**changes requested** review") {
		t.Fatalf("other = %q", other)
	}
}
