package gfi

import "testing"

// The sentence is joined from two parts so that a file or an issue that
// quotes this test is not itself read as a tracking issue.
const keepOpenWords = "keep this " + "issue open"

// "They do not <keep-open sentence>" says the opposite of the sentence: the
// issue is finite work and must stay in the queue.
func TestNegatedKeepOpenSentenceIsNotTracking(t *testing.T) {
	for _, body := range []string{
		"They need their own pull requests and do not " + keepOpenWords + ".",
		"Those two don't " + keepOpenWords + ".",
		"The docs part should never " + keepOpenWords + ".",
	} {
		if why, ok := TrackingReason("", nil, body); ok {
			t.Errorf("TrackingReason = %q; want none for %q", why, body)
		}
	}
}

// A plain keep-open sentence still counts, also next to a negated one.
func TestPlainKeepOpenSentenceStillWins(t *testing.T) {
	for _, body := range []string{
		"Each run appends its report here. Please " + keepOpenWords + ".",
		"The docs part does not " + keepOpenWords + ". The archive does: " + keepOpenWords + ".",
	} {
		if why, ok := TrackingReason("", nil, body); !ok || why != "keep-open" {
			t.Errorf("TrackingReason = %q, %v; want keep-open for %q", why, ok, body)
		}
	}
}
