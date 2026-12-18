package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewfeedback"
)

// A reply the proxy could not check because its own GitHub lookup failed
// transiently arrives without a PR number. It is kept under the PR whose kick
// routed the comment, when that PR is the replying agent's, once per draft.
func TestRecordRefusedReviewReply_TransientKeptOnRoutedPR(t *testing.T) {
	s, err := reviewfeedback.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.RecordKick(feedbackTestKey, []github.FeedbackItem{{ID: "inline:4616203214"}}, now); err != nil {
		t.Fatal(err)
	}
	owner := func(repo string, n int) (string, bool) {
		if repo == "cncf/techdocs" && n == 424 {
			return "quality", true
		}
		return "", false
	}
	transient := proxy.ReviewWriteRefusal{Agent: "quality", Repo: "cncf/techdocs", InReplyTo: "4616203214", Body: "Verified; fixed in abc123.",
		Reason: "the hive's GitHub lookup failed transiently", Transient: true, At: now}
	recordRefusedReviewReply(s, owner, transient, discardLogger())
	// The agent retried and hit the limit again: still one draft.
	recordRefusedReviewReply(s, owner, transient, discardLogger())
	// Another agent's reply, and a reply to a comment no kick routed.
	other := transient
	other.Agent, other.Body = "scanner", "not mine"
	recordRefusedReviewReply(s, owner, other, discardLogger())
	unrouted := transient
	unrouted.InReplyTo, unrouted.Body = "999", "unrouted"
	recordRefusedReviewReply(s, owner, unrouted, discardLogger())

	due := s.BlockedDraftsDue(feedbackTestKey, now, time.Hour)
	if len(due) != 1 || due[0].Body != transient.Body || due[0].InReplyTo != "4616203214" || !due[0].Transient {
		t.Fatalf("drafts = %+v, want the one transient draft", due)
	}
	note := reviewfeedback.NeedsHumanNote("the hive's proxy refused the reply, so it was not posted", nil, due)
	if !strings.Contains(note, "failed transiently") || !strings.Contains(note, "check the thread") {
		t.Fatalf("note does not mark the transient draft:\n%s", note)
	}

	// A permanent refusal names its PR and is kept as before, unmarked.
	permanent := proxy.ReviewWriteRefusal{Agent: "quality", Repo: "cncf/techdocs", Number: 424, InReplyTo: "1", Body: "drafted", At: now}
	recordRefusedReviewReply(s, owner, permanent, discardLogger())
	due = s.BlockedDraftsDue(feedbackTestKey, now, time.Hour)
	if len(due) != 2 || due[1].Body != "drafted" || due[1].Transient {
		t.Fatalf("drafts = %+v, want the permanent draft kept unmarked", due)
	}
	if note := reviewfeedback.NeedsHumanNote("r", nil, due[1:]); strings.Contains(note, "transiently") {
		t.Fatalf("permanent draft marked transient:\n%s", note)
	}
}
