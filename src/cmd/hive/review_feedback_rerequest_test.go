package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewfeedback"
)

// rerequestingFeedbackSource is a fakeFeedbackSource that can also
// re-request reviews, recording each (reviewer, head).
type rerequestingFeedbackSource struct {
	fakeFeedbackSource
	rerequests []string
	err        error
}

func (f *rerequestingFeedbackSource) RerequestReview(_ context.Context, _ string, _ int, reviewer, head string) error {
	if f.err != nil {
		return f.err
	}
	f.rerequests = append(f.rerequests, reviewer+"@"+head)
	return nil
}

func addressedFeedback(head string, rerequested bool) github.PRFeedback {
	return github.PRFeedback{State: "open", HeadSHA: head, Source: "graphql", AddressedChangeRequests: []github.AddressedChangeRequest{{
		Reviewer: "Danathar", ReviewID: "review:900", ReviewURL: "https://github.com/acme/widget/pull/7#pullrequestreview-900",
		Points: []github.AddressedPoint{
			{ID: "review:900", Excerpt: "please drop the privileged flag", ReplyURL: "https://github.com/acme/widget/pull/7#issuecomment-1"},
			{ID: "inline:901", Path: "sandbox/podman.go", Line: 42, Excerpt: "check the containment posture"},
		},
		Rerequested: rerequested,
	}}}
}

// A change request the hive fully addressed re-requests the reviewer once
// per head and posts one note listing what changed; a second pass on the
// same head does neither again, and a new head acts once more.
func TestReviewFeedbackSweep_RerequestsAddressedReviewerOncePerHead(t *testing.T) {
	src := &rerequestingFeedbackSource{fakeFeedbackSource: fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: addressedFeedback("abc1234def", false)}}}
	s := feedbackSweepFor(t, &src.fakeFeedbackSource, &recordingKicker{}, routeTo("quality"), time.Now())
	s.Source = src
	s.Rerequests = &reviewRerequestMemory{}

	res := s.run(context.Background(), parseReviewFeedbackKey)
	if res.Rerequested != 1 || len(src.rerequests) != 1 || src.rerequests[0] != "Danathar@abc1234def" {
		t.Fatalf("res=%+v rerequests=%v, want one re-request of Danathar on the head", res, src.rerequests)
	}
	if len(src.comments) != 1 {
		t.Fatalf("notes = %d, want 1", len(src.comments))
	}
	note := src.comments[0]
	for _, want := range []string{github.ReviewRerequestedMarker("Danathar", "abc1234def"), "please drop the privileged flag", "sandbox/podman.go:42", "never dismisses"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "@Danathar") {
		t.Errorf("note must not @-mention the reviewer:\n%s", note)
	}

	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.rerequests) != 1 || len(src.comments) != 1 {
		t.Fatalf("second pass on the same head acted again: res=%+v rerequests=%v", res, src.rerequests)
	}

	src.byKey[feedbackTestKey] = addressedFeedback("fff0000aaa", false)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 1 || len(src.rerequests) != 2 {
		t.Fatalf("new head: res=%+v rerequests=%v, want a second re-request", res, src.rerequests)
	}
}

// The marker already on the PR for this head (a restarted process) stops the
// re-request; a failed re-request posts no note and is retried.
func TestReviewFeedbackSweep_RerequestMarkerAndFailure(t *testing.T) {
	src := &rerequestingFeedbackSource{fakeFeedbackSource: fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: addressedFeedback("abc1234def", true)}}}
	s := feedbackSweepFor(t, &src.fakeFeedbackSource, &recordingKicker{}, routeTo("quality"), time.Now())
	s.Source = src
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.rerequests) != 0 || len(src.comments) != 0 {
		t.Fatalf("marker on the head must stop the re-request: res=%+v rerequests=%v", res, src.rerequests)
	}

	src.byKey[feedbackTestKey] = addressedFeedback("abc1234def", false)
	src.err = errors.New("boom")
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.comments) != 0 {
		t.Fatalf("failed re-request must post no note: res=%+v comments=%v", res, src.comments)
	}
	src.err = nil
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 1 || len(src.comments) != 1 {
		t.Fatalf("re-request must be retried: res=%+v", res)
	}
}

// A source that cannot re-request reviews skips the step quietly.
func TestReviewFeedbackSweep_RerequestNeedsCapableSource(t *testing.T) {
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: addressedFeedback("abc1234def", false)}}
	s := feedbackSweepFor(t, src, &recordingKicker{}, routeTo("quality"), time.Now())
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.comments) != 0 {
		t.Fatalf("res=%+v comments=%v, want nothing", res, src.comments)
	}
}

// liveFeedbackSource reads feedback through a real github.Client, so the
// client interprets GraphQL's author spellings, and records the sweep's
// writes.
type liveFeedbackSource struct {
	*github.Client
	comments   []string
	rerequests []string
}

func (l *liveFeedbackSource) CreateIssueComment(_ context.Context, _ string, _ int, body string) error {
	l.comments = append(l.comments, body)
	return nil
}

func (l *liveFeedbackSource) IssueCommentPosted(_ context.Context, _ string, _ int, body string) (bool, error) {
	return slices.Contains(l.comments, body), nil
}

func (l *liveFeedbackSource) RerequestReview(_ context.Context, _ string, _ int, reviewer, head string) error {
	l.rerequests = append(l.rerequests, reviewer+"@"+head)
	return nil
}

// Danathar/zfs-aurora-complex#404: the owner asked for changes, a commit nine
// minutes later did what they asked, and the hive's agent replied with the
// handled marker. The PR also carried the hive's shared-CI incident note and
// a red head. GraphQL spells the hive's App bot "hive", not "hive[bot]", and
// the sweep took the reply for someone else's: it routed the review to the
// agent again and then told a person every run ended "with no push and no
// reply". The reply answers the review, so the reviewer is re-requested and
// nobody is kicked or asked.
func TestReviewFeedbackSweep_GraphQLBotReplyAddressesChangeRequest(t *testing.T) {
	const (
		key  = "Danathar/zfs-aurora-complex#404"
		head = "c9cf807d5b77c48f5b42792033ef730ab75e3e84"
	)
	reviewAt := time.Date(2026, 11, 30, 12, 0, 24, 0, time.UTC)
	pushedAt := time.Date(2026, 11, 30, 12, 9, 57, 0, time.UTC)
	kickAt := time.Date(2026, 11, 30, 14, 6, 36, 0, time.UTC)
	replyAt := time.Date(2026, 11, 30, 14, 8, 7, 0, time.UTC)
	hiveBot := map[string]any{"__typename": "Bot", "login": "hive"}
	comment := func(id int64, author map[string]any, assoc, body string, at time.Time, extra map[string]any) map[string]any {
		c := map[string]any{"databaseId": id, "url": "https://github.com/Danathar/zfs-aurora-complex/pull/404#c" + at.Format("150405"),
			"body": body, "createdAt": at.Format(time.RFC3339), "authorAssociation": assoc, "author": author}
		for k, v := range extra {
			c[k] = v
		}
		return c
	}
	pr := map[string]any{
		"state": "OPEN", "isDraft": false, "merged": false, "headRefName": "scanner/fix-404", "headRefOid": head,
		"comments": map[string]any{"nodes": []any{
			comment(100, hiveBot, "NONE", "Build PR Image is red from shared CI incident #364, not this change.\n<!-- hive-shared-ci-364 -->", reviewAt.Add(-time.Hour), nil),
			comment(101, hiveBot, "NONE", "Dropped the privileged flag in c9cf807.\n\n"+github.FeedbackHandledMarker([]string{"review:900"}), replyAt, nil),
		}},
		"reviews": map[string]any{"nodes": []any{
			comment(900, map[string]any{"__typename": "User", "login": "Danathar"}, "OWNER", "Drop the privileged flag from the image build.", reviewAt, map[string]any{"state": "CHANGES_REQUESTED"}),
		}},
		"reviewThreads": map[string]any{"nodes": []any{}},
		"commits": map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{
			"committedDate": pushedAt.Format(time.RFC3339), "statusCheckRollup": map[string]any{"state": "FAILURE"}}}}},
	}
	payload, err := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pr}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/graphql") {
			if strings.Contains(r.URL.Path, "/404") {
				t.Errorf("REST read %s: the feedback must be read over GraphQL", r.URL.Path)
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	client := github.NewClientForTest(srv.URL, "Danathar", []string{"zfs-aurora-complex"}, discardLogger())
	client.SetAppBotLogin("hive[bot]")
	client.SetHiveIdentity(github.HiveIdentity{AppLogin: "hive[bot]"})
	src := &liveFeedbackSource{Client: client}

	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, &fakeFeedbackSource{}, kicker, routeTo("scanner"), kickAt)
	s.Source = src
	s.Owners = map[string]string{key: "scanner"}
	s.Rerequests = &reviewRerequestMemory{}
	s.Retry = reviewfeedback.RetryPolicy{MaxRetries: 0, Backoff: time.Hour}
	review := []github.FeedbackItem{{ID: "review:900", Kind: github.PRCommentReview, Author: "Danathar", CreatedAt: reviewAt}}
	if err := s.Store.RecordKickHead(key, review, head, kickAt); err != nil {
		t.Fatal(err)
	}

	for _, at := range []time.Time{
		time.Date(2026, 12, 1, 7, 42, 46, 0, time.UTC),
		time.Date(2026, 12, 1, 14, 47, 28, 0, time.UTC),
	} {
		s.Now = at
		res := s.run(context.Background(), parseReviewFeedbackKey)
		if res.Kicked != 0 || res.Retried != 0 || res.Stranded != 0 || res.NeedsHuman != 0 || len(kicker.kicks) != 0 {
			t.Fatalf("%v: res=%+v kicks=%v, want the answered review neither re-routed nor handed to a person", at, res, kicker.kicks)
		}
	}
	if len(src.rerequests) != 1 || src.rerequests[0] != "Danathar@"+head {
		t.Fatalf("rerequests = %v, want Danathar re-requested once on the head", src.rerequests)
	}
	for _, c := range src.comments {
		if strings.Contains(c, github.FeedbackNeedsHumanMarker) {
			t.Fatalf("needs-human note posted for an answered review:\n%s", c)
		}
	}
	if len(src.comments) != 1 || !strings.Contains(src.comments[0], github.ReviewRerequestedMarker("Danathar", head)) {
		t.Fatalf("comments = %q, want only the re-request note", src.comments)
	}
}

// staleApprovalFeedbackSource is a fakeFeedbackSource that can re-request a
// stale approver, recording each (reviewer, head).
type staleApprovalFeedbackSource struct {
	fakeFeedbackSource
	rerequests []string
}

func (f *staleApprovalFeedbackSource) RerequestStaleApproval(_ context.Context, _ string, _ int, reviewer, head string) error {
	f.rerequests = append(f.rerequests, reviewer+"@"+head)
	return nil
}

func staleApprovalFeedback(head string, rerequested bool) github.PRFeedback {
	return github.PRFeedback{State: "open", HeadSHA: head, Source: "graphql", StaleApprovals: []github.StaleApproval{{
		Reviewer: "Danathar", ReviewID: "review:900", ReviewURL: "https://github.com/acme/widget/pull/7#pullrequestreview-900",
		ApprovedSHA: "aaa1111bbb", Rerequested: rerequested,
	}}}
}

// hivecommons/hive#22901: the hive pushed after a person approved, Prow
// stripped lgtm, and nothing told anyone. The approver is re-requested once
// per head with a note; the marker on the head stops a repeat.
func TestReviewFeedbackSweep_RerequestsStaleApproverOncePerHead(t *testing.T) {
	src := &staleApprovalFeedbackSource{fakeFeedbackSource: fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: staleApprovalFeedback("ccc2222ddd", false)}}}
	s := feedbackSweepFor(t, &src.fakeFeedbackSource, &recordingKicker{}, routeTo("quality"), time.Now())
	s.Source = src
	s.Rerequests = &reviewRerequestMemory{}

	res := s.run(context.Background(), parseReviewFeedbackKey)
	if res.Rerequested != 1 || len(src.rerequests) != 1 || src.rerequests[0] != "Danathar@ccc2222ddd" {
		t.Fatalf("res=%+v rerequests=%v, want one re-request of Danathar on the new head", res, src.rerequests)
	}
	if len(src.comments) != 1 || !strings.Contains(src.comments[0], github.ReviewRerequestedMarker("Danathar", "ccc2222ddd")) {
		t.Fatalf("comments = %q, want one stale-approval note with the head marker", src.comments)
	}
	if strings.Contains(src.comments[0], "@Danathar") {
		t.Errorf("note must not @-mention the reviewer:\n%s", src.comments[0])
	}
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.rerequests) != 1 {
		t.Fatalf("second pass on the same head acted again: res=%+v rerequests=%v", res, src.rerequests)
	}

	src.byKey[feedbackTestKey] = staleApprovalFeedback("eee3333fff", true)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.rerequests) != 1 {
		t.Fatalf("marker on the head must stop the re-request: res=%+v rerequests=%v", res, src.rerequests)
	}
}
