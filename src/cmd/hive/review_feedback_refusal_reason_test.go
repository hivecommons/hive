package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewfeedback"
)

// ownershipRefusal is the review-thread gate's refusal as the proxy hands it
// to OnRefused (reviewThreadRefusalText): the reason, then instructions meant
// for the agent.
const ownershipRefusal = "review-thread write refused: Danathar/zfs-kinoite-complex#678 was opened by agent scanner, not by sec-check. " +
	"Replies inside review threads and PR review comments are allowed only on a PR the hive's own agent opened, and only for the agent that opened it. " +
	"Do NOT retry, do NOT post the reply as an issue comment instead, and NEVER post a test or probe comment. " +
	"Stop here: the hive's review-feedback sweep hands your drafted reply to a person."

// refusedReplySweep records each refusal through the proxy's OnRefused hook,
// as production does, and returns a sweep over the same store whose log lines
// land in logs.
func refusedReplySweep(t *testing.T, refusals ...proxy.ReviewWriteRefusal) (reviewFeedbackSweep, *fakeFeedbackSource, *bytes.Buffer) {
	t.Helper()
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
	g := newReviewThreadGuard(func() string { return "cncf" }, func() string { return "" }, discardLogger())
	for _, r := range refusals {
		g.OnRefused(r)
	}
	fb := openDraftFeedback()
	fb.Items = nil
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: fb}}
	var logs bytes.Buffer
	s := reviewFeedbackSweep{
		Source: src, Store: openReviewFeedbackStore(discardLogger()), Kicker: &recordingKicker{}, Route: routeTo("quality"),
		Now: time.Now(), Logger: slog.New(slog.NewTextHandler(&logs, nil)), Limits: wireTestLimits,
		Owners: map[string]string{feedbackTestKey: "quality"},
	}
	return s, src, &logs
}

func refusedReply(inReplyTo, body, reason string) proxy.ReviewWriteRefusal {
	return proxy.ReviewWriteRefusal{Agent: "sec-check", Repo: "cncf/techdocs", Number: 424, InReplyTo: inReplyTo, Body: body, Reason: reason, At: time.Now()}
}

func onlyNote(t *testing.T, s reviewFeedbackSweep, src *fakeFeedbackSource) string {
	t.Helper()
	res := s.run(context.Background(), parseReviewFeedbackKey)
	if res.NeedsHuman != 1 || len(src.comments) != 1 {
		t.Fatalf("needs_human=%d comments=%d, want one note", res.NeedsHuman, len(src.comments))
	}
	return src.comments[0]
}

// The needs-human note and its WARN line say why the proxy refused the reply.
// On Danathar/zfs-kinoite-complex#678 (2026-12-01) the refusal was an
// ownership mismatch, but the note said only "the hive's proxy refused the
// reply" and read like a rate-limit problem.
func TestReviewFeedbackSweep_RefusedReplyNoteNamesTheRefusalReason(t *testing.T) {
	s, src, logs := refusedReplySweep(t, refusedReply("4616203214", "Verified the scorecard; fixed in abc123.", ownershipRefusal))
	note := onlyNote(t, s, src)
	const why = "Danathar/zfs-kinoite-complex#678 was opened by agent scanner, not by sec-check"
	for _, want := range []string{github.FeedbackNeedsHumanMarker, "could not post its replies", "the hive's proxy refused the reply (" + why + "), so it was not posted", "fixed in abc123"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "Do NOT retry") {
		t.Errorf("the note must carry the refusal reason, not the instructions meant for the agent:\n%s", note)
	}
	line := needsHumanLogLine(t, logs.String())
	if !strings.Contains(line, "refusal_reason=") || !strings.Contains(line, why) {
		t.Errorf("needs-human WARN line must carry refusal_reason %q:\n%s", why, line)
	}
}

// A draft recorded without a reason (stored before reasons were kept, or a
// refusal the proxy gave none for) still renders with the original wording.
func TestReviewFeedbackSweep_RefusedReplyWithoutReasonKeepsTheOriginalText(t *testing.T) {
	s, src, logs := refusedReplySweep(t, refusedReply("4616203214", "Verified the scorecard; fixed in abc123.", ""))
	note := onlyNote(t, s, src)
	if !strings.Contains(note, "the hive's proxy refused the reply, so it was not posted") {
		t.Errorf("a draft without a reason must keep the original wording:\n%s", note)
	}
	if line := needsHumanLogLine(t, logs.String()); strings.Contains(line, "refusal_reason=") {
		t.Errorf("no refusal reason to log, got:\n%s", line)
	}
}

// Drafts refused for different reasons list each distinct reason once.
func TestReviewFeedbackSweep_RefusedRepliesListEachDistinctReasonOnce(t *testing.T) {
	const timeout = "the proxy could not evaluate the review_ownership policy for this request (the policy check failed or timed out), so the write is refused: policy checks fail closed. Retry shortly; if it keeps happening, report it to the operator as a hive fault."
	s, src, logs := refusedReplySweep(t,
		refusedReply("1", "first draft", ownershipRefusal),
		refusedReply("2", "second draft", timeout),
		refusedReply("3", "third draft", ownershipRefusal),
	)
	note := onlyNote(t, s, src)
	const owner = "Danathar/zfs-kinoite-complex#678 was opened by agent scanner, not by sec-check"
	const callback = "the proxy could not evaluate the review_ownership policy for this request (the policy check failed or timed out), so the write is refused: policy checks fail closed"
	for _, why := range []string{owner, callback} {
		if n := strings.Count(note, why); n != 1 {
			t.Errorf("reason %q listed %d times, want once:\n%s", why, n, note)
		}
	}
	if !strings.Contains(note, "the hive's proxy refused the reply ("+owner+"; "+callback+"), so it was not posted") {
		t.Errorf("both reasons must be listed in the needs-human reason:\n%s", note)
	}
	line := needsHumanLogLine(t, logs.String())
	if !strings.Contains(line, owner) || !strings.Contains(line, "policy checks fail closed") {
		t.Errorf("WARN line must carry both reasons:\n%s", line)
	}
}

// The reason is one line and never carries a credential, even when the
// refusal quotes an error that embedded one in a URL.
func TestReviewFeedbackSweep_RefusalReasonIsOneLineWithoutCredentials(t *testing.T) {
	leaky := "review-thread write refused: could not resolve which PR review comment 9 belongs to " +
		"(Get \"https://x-access-token:ghs_abcdefghijklmnopqrstuvwxyz0123@api.github.com/repos/o/r/pulls/comments/9?access_token=sekrit123\":\n dial tcp: i/o timeout)" +
		". Do NOT retry."
	s, src, logs := refusedReplySweep(t, refusedReply("9", "drafted", leaky))
	note := onlyNote(t, s, src)
	for _, secret := range []string{"ghs_abcdefghijklmnopqrstuvwxyz0123", "x-access-token:", "sekrit123"} {
		if strings.Contains(note, secret) || strings.Contains(logs.String(), secret) {
			t.Errorf("credential %q leaked:\nnote:\n%s\nlogs:\n%s", secret, note, logs.String())
		}
	}
	var reasonLine string
	for _, l := range strings.Split(note, "\n") {
		if strings.Contains(l, "proxy refused the reply (") {
			reasonLine = l
		}
	}
	if !strings.Contains(reasonLine, "could not resolve which PR review comment 9") || !strings.Contains(reasonLine, "dial tcp: i/o timeout)), so it was not posted") {
		t.Errorf("reason must be on one line:\n%s", note)
	}
}

func needsHumanLogLine(t *testing.T, logs string) string {
	t.Helper()
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, "cannot route to an agent, asking a person") {
			return l
		}
	}
	t.Fatalf("no needs-human WARN line in:\n%s", logs)
	return ""
}
