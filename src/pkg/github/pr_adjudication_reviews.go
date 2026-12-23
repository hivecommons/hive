package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// AdjudicationReview is one submitted review on a pull request, reduced to
// what the stall-fallback lift reads (hivecommons/hive#25831).
type AdjudicationReview struct {
	Author string
	// AuthorIsBot reports that Author is a bot or GitHub App account, so a
	// person whose login equals an App's slug is not mistaken for the App.
	AuthorIsBot bool
	CommitID    string
	Body        string
	SubmittedAt time.Time
}

// AdjudicationReviewsSince lists the pull request's submitted reviews with a
// submission time after since, oldest first. Pending reviews (no submission
// time) are skipped.
func (c *Client) AdjudicationReviewsSince(ctx context.Context, repo string, number int, since time.Time) ([]AdjudicationReview, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	return collectPages(
		func(opts *gh.ListOptions) ([]*gh.PullRequestReview, *gh.Response, error) {
			return c.client.PullRequests.ListReviews(ctx, owner, name, number, opts)
		},
		func(rv *gh.PullRequestReview) (AdjudicationReview, bool) { return adjudicationReviewFrom(rv, since) },
	)
}

func adjudicationReviewFrom(rv *gh.PullRequestReview, since time.Time) (AdjudicationReview, bool) {
	if rv == nil || rv.SubmittedAt == nil || !rv.SubmittedAt.After(since) {
		return AdjudicationReview{}, false
	}
	return AdjudicationReview{
		Author:      strings.TrimSpace(rv.GetUser().GetLogin()),
		AuthorIsBot: strings.EqualFold(rv.GetUser().GetType(), "Bot") || strings.HasSuffix(strings.ToLower(rv.GetUser().GetLogin()), "[bot]"),
		CommitID:    rv.GetCommitID(),
		Body:        rv.GetBody(),
		SubmittedAt: rv.SubmittedAt.Time,
	}, true
}

// Adjudication markers, as the reviewer lane's policy defines them
// (src/policies/reviewer-lane.md "Reviewer adjudication", mirrored in
// src/pkg/policies/defaults/reviewer-lane.md). The stall fallback's
// needs-human lift reads them as the adjudicator's clearance, and
// reviewerAdjudicationMarker (external_verdict.go) strips every spelling of
// them from external review text. A wording change in the policy must be made
// in all three places.
const (
	AdjudicationMarkerDeEscalate = "REVIEWER ADJUDICATION: DE-ESCALATE"
	AdjudicationMarkerRepair     = "REVIEWER ADJUDICATION: REPAIR"
)

// asciiUpper upper-cases ASCII letters only. strings.ToUpper also maps
// non-ASCII runes onto ASCII ones (dotless i U+0131 becomes I), which would
// let a spelling the sanitizer never saw match a marker.
func asciiUpper(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r - 'a' + 'A'
		}
		return r
	}, s)
}

// AdjudicationClears reports whether body opens (first non-blank line, ASCII
// case-insensitive) with the DE-ESCALATE or REPAIR marker. The first-line
// match is this code's own anti-forgery requirement, not the policy's: the
// policy's body template merely satisfies it, so relaxing placement in the
// policy would silently break the lift.
func AdjudicationClears(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			line = asciiUpper(line)
			return strings.HasPrefix(line, AdjudicationMarkerDeEscalate) || strings.HasPrefix(line, AdjudicationMarkerRepair)
		}
	}
	return false
}

// AdjudicatorLogins returns the logins a hive-posted adjudication review can
// carry: the author App and, when reviews are relayed as the reviewer App
// (reviewPoster), the reviewer App.
func (c *Client) AdjudicatorLogins() []string {
	if c == nil {
		return nil
	}
	var out []string
	if l := strings.TrimSpace(c.appBotLogin); l != "" {
		out = append(out, l)
	}
	if _, l, ok := c.postingReviewer(); ok {
		out = append(out, l)
	}
	return out
}
