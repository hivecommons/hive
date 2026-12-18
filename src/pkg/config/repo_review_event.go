package config

import (
	"fmt"
	"strings"
)

// Per-repo review event (project.repo_policies[].review_event,
// hivecommons/hive#20137).
//
// Every review the swarm posts reaches GitHub as a COMMENT by default: the
// verdict travels in the hive's own records, and the PR header and merge box
// show nothing. A repo that sets review_event: request_changes asks the
// review relay to post a changes_requested or reject verdict as a GitHub
// "Request changes" review pinned to the reviewed commit, so a ruleset or
// branch protection rule that requires pull requests can hold the merge on
// it. The relay dismisses its own change request when a later verdict on a
// newer head, or a trusted person's approval of the current head, clears it.
//
// The setting never makes the hive APPROVE anything, and it changes nothing
// for a repo that does not set it: that repo keeps COMMENT-only reviews on
// PRs the hive did not open (hivecommons/hive#9590).

// RepoReviewEvent is one repo's review_event mode.
type RepoReviewEvent string

const (
	// RepoReviewEventComment posts every swarm review as a COMMENT (the
	// default; also what an unset value means).
	RepoReviewEventComment RepoReviewEvent = "comment"
	// RepoReviewEventRequestChanges posts a blocking verdict as a
	// REQUEST_CHANGES review.
	RepoReviewEventRequestChanges RepoReviewEvent = "request_changes"
)

// ParseRepoReviewEvent reads a configured review_event. Empty is comment;
// the dashed spelling "request-changes" is accepted. ok is false for
// anything else.
func ParseRepoReviewEvent(s string) (RepoReviewEvent, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", string(RepoReviewEventComment):
		return RepoReviewEventComment, true
	case string(RepoReviewEventRequestChanges), "request-changes":
		return RepoReviewEventRequestChanges, true
	}
	return "", false
}

// RepoReviewEventFor resolves repo's review_event. A repo with no policy row,
// an unset value, or a value that does not parse is comment: the setting
// only ever widens what the relay posts when it was spelled correctly.
func (c *Config) RepoReviewEventFor(repo string) RepoReviewEvent {
	if rp, ok := c.RepoPolicyFor(repo); ok {
		if ev, valid := ParseRepoReviewEvent(rp.ReviewEvent); valid {
			return ev
		}
	}
	return RepoReviewEventComment
}

// RepoRequestsChanges reports whether repo opted in to posting blocking
// verdicts as REQUEST_CHANGES reviews.
func (c *Config) RepoRequestsChanges(repo string) bool {
	return c.RepoReviewEventFor(repo) == RepoReviewEventRequestChanges
}

// validateRepoReviewEvent refuses a review_event that is not a known mode. It
// is a new key, so it is strict.
func (c *Config) validateRepoReviewEvent() error {
	for i, rp := range c.Project.RepoPolicies {
		if _, ok := ParseRepoReviewEvent(rp.ReviewEvent); !ok {
			return fmt.Errorf("project.repo_policies[%d].review_event: unknown value %q (want comment or request_changes)", i, rp.ReviewEvent)
		}
	}
	return nil
}
