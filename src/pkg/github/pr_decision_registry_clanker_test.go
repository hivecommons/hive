package github

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28309: opened by a login that runs a relay, with no
// author/<kind> label. Both ways of sending it back refused it.
func TestADirectionReachesAClankerKnownFromTheRegistry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		author string
		labels []string
		want   bool
	}{
		{"a registered relay's login", "relayer", nil, true},
		{"the registry against an author/human label", "relayer", []string{"author/human"}, false},
		{"nobody the hive knows", "someone", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(79, tc.author, append([]string{PRNeedsDecisionStageLabel}, tc.labels...), humanComment(70, "maintainer", "/hive note update the two documents"))
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"maintainer": "write"})
			c.SetRelayKnownFunc(func(login string) bool { return login == "relayer" })
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")})
			if err != nil {
				t.Fatal(err)
			}
			req, ok := store.For("org/repo", 79, liveDecisionHead)
			if ok != tc.want || (len(result.PRDecisions) == 1) != tc.want || ok && (req.IsApproval() || req.Body != "update the two documents") {
				t.Fatalf("/hive note recorded %+v (%v), want %v; result %+v", req, ok, tc.want, result)
			}
			if posted := strings.Join(rec.posted[79], "\n"); strings.Contains(posted, "Direction recorded by") != tc.want {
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
