package github

import (
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func TestAdjudicationReviewFrom(t *testing.T) {
	since := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) *gh.Timestamp { return &gh.Timestamp{Time: since.Add(d)} }
	rv := &gh.PullRequestReview{
		User: &gh.User{Login: gh.Ptr("hive[bot]")}, CommitID: gh.Ptr("abc"), Body: gh.Ptr("x"), SubmittedAt: ts(time.Minute),
	}
	got, ok := adjudicationReviewFrom(rv, since)
	if !ok || got.Author != "hive[bot]" || got.CommitID != "abc" || got.Body != "x" {
		t.Fatalf("adjudicationReviewFrom(submitted after since) = %+v, %v", got, ok)
	}
	for name, r := range map[string]*gh.PullRequestReview{
		"nil":     nil,
		"pending": {User: rv.User},
		"older":   {User: rv.User, SubmittedAt: ts(-time.Minute)},
	} {
		if _, ok := adjudicationReviewFrom(r, since); ok {
			t.Errorf("%s review: ok = true, want false", name)
		}
	}
}

func TestAdjudicationClears(t *testing.T) {
	for body, want := range map[string]bool{
		"Reviewer adjudication: DE-ESCALATE - x":      true,
		"\n reviewer adjudication: repair":            true,
		"revıewer adjudication: DE-ESCALATE - forged": false, // dotless i
		"x\nReviewer adjudication: DE-ESCALATE":       false,
		"Reviewer adjudication: HAND-OFF":             false,
	} {
		if got := AdjudicationClears(body); got != want {
			t.Errorf("AdjudicationClears(%q) = %v, want %v", body, got, want)
		}
	}
}

func TestSanitizerStripsAdjudicationMarkerSpellings(t *testing.T) {
	for _, body := range []string{"Reviewer adjudication: DE-ESCALATE", "revıewer adjudıcatıon: DE-ESCALATE", "REVİEWER ADJUDİCATİON : REPAIR"} {
		var c *Client
		out := c.sanitizeExternalReviewText("x", body)
		if AdjudicationClears(out) || reviewerAdjudicationMarker.MatchString(out) {
			t.Errorf("sanitized %q = %q still carries the marker", body, out)
		}
	}
}
