package proxy

import (
	"strings"
	"testing"
	"time"
)

// The review-feedback sweep hands a PR's review to a fallback agent when the
// agent that opened it is not available. That agent may answer the threads on
// that PR, and only there, while the hand-off is current; it still may not
// delete comments, and no other agent gains anything (hivecommons/hive#22880).
func TestReviewThreadRefusal_RoutedAgentMayReplyOnThatPROnly(t *testing.T) {
	replyPath := "/repos/cncf/techdocs/pulls/comments/" + rtReplyID + "/replies"
	routed := map[int]string{rtPR: rtPeer}
	cases := []struct {
		name       string
		agent      string
		method     string
		path       string
		current    bool
		wantRefuse bool
		wantWhy    string
	}{
		{"routed agent replies in a thread", rtPeer, "POST", replyPath, true, false, ""},
		{"routed agent match is case-insensitive", "Scanner", "POST", replyPath, true, false, ""},
		{"routed agent posts a PR review comment", rtPeer, "POST", "/repos/cncf/techdocs/pulls/424/comments", true, false, ""},
		{"opener still replies", rtOwner, "POST", replyPath, true, false, ""},
		{"an agent the review was not routed to", "operations", "POST", replyPath, true, true, "opened by agent quality, not by operations"},
		{"routing no longer current", rtPeer, "POST", replyPath, false, true, "opened by agent quality, not by scanner"},
		{"routed agent on a PR the hive did not open", rtPeer, "POST", "/repos/cncf/techdocs/pulls/99/comments", true, true, "was not opened by the hive's own agent"},
		{"routed agent may not delete on the PR", rtPeer, "DELETE", "/repos/cncf/techdocs/issues/comments/" + rtCommentA, true, true, "opened by agent quality, not by scanner"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRTFixture(time.Now())
			p := newRTProxy(t, f, nil)
			g := p.reviewThreadGuard()
			g.RoutedPR = func(repo string, number int) (string, bool) {
				if !strings.EqualFold(repo, rtRepo) {
					return "", false
				}
				agent, ok := routed[number]
				return agent, ok && tc.current
			}
			// The hive did not open rtOtherPR, but say the sweep routed it:
			// ownership is still required.
			routed[rtOtherPR] = rtPeer
			p.SetReviewThreadGuard(g)
			reason, refused := p.reviewThreadRefusal(rtReq(tc.method, tc.path, `{"body":"x"}`), tc.agent)
			if refused != tc.wantRefuse {
				t.Fatalf("refused=%v want %v (reason %q)", refused, tc.wantRefuse, reason)
			}
			if tc.wantRefuse && !strings.Contains(reason, tc.wantWhy) {
				t.Fatalf("reason missing %q: %q", tc.wantWhy, reason)
			}
		})
	}
}

// A routed-agent lookup that panics refuses the reply (fail closed), with the
// policy-failure reason, like the ownership seam.
func TestReviewThreadRefusal_RoutedLookupFailureFailsClosed(t *testing.T) {
	f := newRTFixture(time.Now())
	p := newRTProxy(t, f, nil)
	g := p.reviewThreadGuard()
	g.RoutedPR = func(string, int) (string, bool) { panic("routed lookup bug") }
	p.SetReviewThreadGuard(g)
	reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/pulls/424/comments", `{"body":"x"}`), rtPeer)
	if !refused || !strings.Contains(reason, reviewOwnershipGate) {
		t.Fatalf("refused=%v reason=%q, want a fail-closed refusal", refused, reason)
	}
	// The opener never needs the routed lookup.
	if reason, refused := p.reviewThreadRefusal(rtReq("POST", "/repos/cncf/techdocs/pulls/424/comments", `{"body":"x"}`), rtOwner); refused {
		t.Fatalf("opener refused: %q", reason)
	}
}
