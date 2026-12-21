package github

import "time"

// AdjudicationReview is one submitted review on a pull request, reduced to
// what the stall-fallback lift reads (hivecommons/hive#25831).
type AdjudicationReview struct {
	Author      string
	CommitID    string
	Body        string
	SubmittedAt time.Time
}
