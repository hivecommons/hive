package github

import (
	"context"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// deadlineRecordingPRReader serves one PR and records, for every read, when it
// was made and the deadline its context carried.
type deadlineRecordingPRReader struct {
	pr ReviewedPR
	mu sync.Mutex
	at []time.Time
	dl []time.Time
}

func (r *deadlineRecordingPRReader) ReviewedPR(ctx context.Context, _ string, _ int) (ReviewedPR, error) {
	dl, _ := ctx.Deadline()
	r.mu.Lock()
	r.at = append(r.at, time.Now())
	r.dl = append(r.dl, dl)
	r.mu.Unlock()
	return r.pr, nil
}

// The record step's PR read (the one that binds the verdict's head and body
// digest) gets the whole record budget, measured from after the review post.
// The budget used to start at admission, so a slow post spent it and the read
// failed with "context deadline exceeded" (hivecommons/hive#26550).
func TestExternalVerdictRecordBudgetStartsAfterThePost(t *testing.T) {
	h := newExternalVerdictTestClient(t, ReviewedPR{HeadSHA: externalTestHead, Author: "someone", Title: "t", Body: "b", Base: "v6"})
	reader := &deadlineRecordingPRReader{pr: ReviewedPR{HeadSHA: externalTestHead, Author: "someone", Title: "t", Body: "b", Base: "v6"}}
	h.client.SetReviewedPRReader(reader)

	const postDelay = 50 * time.Millisecond
	var postReturned time.Time
	h.client.externalVerdictState().post = func(ctx context.Context, _ string, _ int, r *gh.PullRequestReviewRequest) error {
		// A slow post: wait out postDelay, or give up with the post's context.
		select {
		case <-time.After(postDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
		h.posted = append(h.posted, r)
		postReturned = time.Now()
		return nil
	}

	report := externalReport(t, "o/r", 26550, "correctness", "approve", externalTestHead)
	out, err := h.client.SubmitExternalVerdict(context.Background(), externalRequest("o/r", 26550, "granted", report))
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if !out.OK || !out.Recorded {
		t.Fatalf("outcome = %+v, want recorded", out)
	}
	if postReturned.IsZero() {
		t.Fatalf("the review was not posted; the test needs the posting path")
	}

	reader.mu.Lock()
	defer reader.mu.Unlock()
	checked := 0
	for i, at := range reader.at {
		if at.Before(postReturned) {
			continue // a pre-post read runs under its own read deadline
		}
		checked++
		dl := reader.dl[i]
		if dl.IsZero() {
			t.Fatalf("record-phase PR read %d carried no deadline", i)
		}
		if want := postReturned.Add(externalVerdictRecordTimeout); dl.Before(want) {
			t.Errorf("record-phase PR read %d deadline = %s, want at least %s after the post returned (budget was spent before the record began by %s)",
				i, dl.Format(time.RFC3339Nano), externalVerdictRecordTimeout, want.Sub(dl))
		}
	}
	if checked == 0 {
		t.Fatalf("no PR read happened after the post; the record step must read the PR to bind head and body digest (reads at %v)", reader.at)
	}
}
