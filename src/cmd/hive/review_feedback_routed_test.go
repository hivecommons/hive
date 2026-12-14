package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewfeedback"
)

// When the opener is not available the sweep kicks a fallback agent. The
// sweep records that agent, and the proxy's review-thread guard reports it for
// the PR, so the gate lets it post the replies the brief asks for instead of
// refusing every one and handing it to a person (hivecommons/hive#22880).
func TestReviewFeedbackSweep_FallbackKickIsTheRoutedReplier(t *testing.T) {
	t.Setenv(reviewfeedback.DirEnvVar, t.TempDir())
	reviewFeedbackStoreMu.Lock()
	prev := reviewFeedbackStore
	reviewFeedbackStore = nil
	reviewFeedbackStoreMu.Unlock()
	t.Cleanup(func() {
		reviewFeedbackStoreMu.Lock()
		reviewFeedbackStore = prev
		reviewFeedbackStoreMu.Unlock()
	})

	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: openDraftFeedback()}}
	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, src, kicker, routeTo("scanner"), time.Now())
	s.Store = openReviewFeedbackStore(discardLogger())
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 1 || len(kicker.kicks["scanner"]) != 1 {
		t.Fatalf("res = %+v kicks = %v, want one kick to the fallback", res, kicker.kicks)
	}

	g := newReviewThreadGuard(func() string { return "cncf" }, func() string { return "hive-app[bot]" }, discardLogger())
	if g.RoutedPR == nil {
		t.Fatal("the guard has no routed-agent seam")
	}
	if agent, ok := g.RoutedPR("cncf/techdocs", 424); !ok || agent != "scanner" {
		t.Fatalf("routed = (%q, %v), want scanner", agent, ok)
	}
	if agent, ok := g.RoutedPR("cncf/techdocs", 425); ok {
		t.Fatalf("a PR the sweep did not route reports %q", agent)
	}
}

// A transient reply from the agent the PR's review was routed to is kept for
// the needs-human note like the opener's; an agent the review was not routed
// to still gets nothing kept.
func TestRecordRefusedReviewReply_TransientFromRoutedAgentKept(t *testing.T) {
	s, err := reviewfeedback.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.RecordKickRouted(feedbackTestKey, []github.FeedbackItem{{ID: "inline:4810639703"}}, "sha", "scanner", now); err != nil {
		t.Fatal(err)
	}
	owner := func(repo string, n int) (string, bool) {
		if repo == "cncf/techdocs" && n == 424 {
			return "operations", true
		}
		return "", false
	}
	r := proxy.ReviewWriteRefusal{Agent: "scanner", Repo: "cncf/techdocs", InReplyTo: "4810639703", Body: "Fixed in abc123.",
		Reason: "the hive's GitHub lookup failed transiently", Transient: true, At: now}
	recordRefusedReviewReply(s, owner, r, discardLogger())
	other := r
	other.Agent, other.Body = "quality", "not routed to me"
	recordRefusedReviewReply(s, owner, other, discardLogger())

	due := s.BlockedDraftsDue(feedbackTestKey, now, time.Hour)
	if len(due) != 1 || due[0].Agent != "scanner" || due[0].Body != r.Body {
		t.Fatalf("drafts = %+v, want only the routed agent's draft", due)
	}
}
