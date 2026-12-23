package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

func outdatedRequestPR(head string) github.PullRequest {
	return github.PullRequest{Repo: "techdocs", Number: 424, HeadSHA: head, CIStatus: "success", Protection: &github.ProtectionFacts{
		ChangesRequestedBy: []string{"Danathar"}, ChangesRequestedByWriters: []string{"Danathar"},
		ChangesRequestedCommits: map[string]string{"Danathar": "00ea1cf"},
	}}
}

func enumerated(prs ...github.PullRequest) *github.ActionableResult {
	res := &github.ActionableResult{}
	res.PRs.Items = prs
	return res
}

// hivecommons/hive#26470: a change request on an older commit than the green
// head re-requests its reviewer once per head, with one note; a failed
// re-request is retried, and a new head asks once more.
func TestReviewFeedbackSweep_RerequestsOutdatedRequestOncePerHead(t *testing.T) {
	src := &rerequestingFeedbackSource{fakeFeedbackSource: fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: {State: "open", HeadSHA: "0d2a888", Source: "graphql"}}}}
	s := feedbackSweepFor(t, &src.fakeFeedbackSource, &recordingKicker{}, routeTo("quality"), time.Now())
	s.Source = src
	s.Rerequests = &reviewRerequestMemory{}
	store := review.NewHumanChangeRequests("")
	s.ReReviews = reReviewsWaiting("cncf", enumerated(outdatedRequestPR("0d2a888")), store)

	src.err = errors.New("boom")
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || res.Errors != 1 || len(src.comments) != 0 {
		t.Fatalf("failed re-request: res=%+v comments=%v", res, src.comments)
	}
	src.err = nil
	for range 2 {
		s.run(context.Background(), parseReviewFeedbackKey)
	}
	if len(src.rerequests) != 1 || src.rerequests[0] != "Danathar@0d2a888" {
		t.Fatalf("rerequests = %v, want Danathar once on the head", src.rerequests)
	}
	if len(src.comments) != 1 || !strings.Contains(src.comments[0], github.ReviewRerequestedMarker("Danathar", "0d2a888")) {
		t.Fatalf("comments = %q, want one note with the marker", src.comments)
	}

	// The PR moved on but the enumeration has not seen it: wait for it.
	src.byKey[feedbackTestKey] = github.PRFeedback{State: "open", HeadSHA: "fff0000", Source: "graphql"}
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 {
		t.Fatalf("re-requested on a head the enumeration has not read: %+v", res)
	}
	s.ReReviews = reReviewsWaiting("cncf", enumerated(outdatedRequestPR("fff0000")), store)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 1 || len(src.rerequests) != 2 {
		t.Fatalf("new head: res=%+v rerequests=%v", res, src.rerequests)
	}

	// After a restart the marker on the PR is what stops a repeat.
	s.Rerequests = &reviewRerequestMemory{}
	src.byKey[feedbackTestKey] = github.PRFeedback{State: "open", HeadSHA: "fff0000", Source: "graphql", RerequestedMarkers: map[string]bool{"danathar@fff0000": true}}
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Rerequested != 0 || len(src.rerequests) != 2 {
		t.Fatalf("marker on the head must stop the re-request: res=%+v rerequests=%v", res, src.rerequests)
	}
}

// A request the hive recorded against the head, a reviewer already asked
// again and a red head are not waiting on a re-request.
func TestReReviewsWaitingLeavesOut(t *testing.T) {
	const key = "cncf/techdocs#424"
	store := review.NewHumanChangeRequests("")
	if got := reReviewsWaiting("cncf", enumerated(outdatedRequestPR("0d2a888")), store); len(got[key].Waits) != 1 || got[key].Head != "0d2a888" {
		t.Fatalf("waiting = %+v, want %s", got, key)
	}
	asked := outdatedRequestPR("0d2a888")
	asked.RequestedReviewers = []string{"danathar"}
	red := outdatedRequestPR("0d2a888")
	red.CIStatus = "failure"
	if got := reReviewsWaiting("cncf", enumerated(asked, red), store); len(got) != 0 {
		t.Fatalf("waiting = %+v, want none", got)
	}
	if err := store.Record(review.HumanChangeRequest{Repo: "cncf/techdocs", Number: 424, HeadSHA: "0d2a888", Actor: "Danathar",
		Source: review.HumanChangeRequestSourceReview, SourceID: 1, Body: "still needed", CarriedFromHead: "00ea1cf", RecordedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := reReviewsWaiting("cncf", enumerated(outdatedRequestPR("0d2a888")), store); len(got) != 0 {
		t.Fatalf("a request carried to the head: waiting = %+v, want none", got)
	}
	if got := reReviewsWaiting("cncf", nil, store); len(got) != 0 {
		t.Fatalf("no enumeration: %+v", got)
	}
}
