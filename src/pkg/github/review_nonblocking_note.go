package github

import (
	"context"
	"strings"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/review"
)

// nonBlockingChangeRequestNote is the sentence appended to a posted review
// whose every requested change is a low or info finding on a PR the hive did
// not author (review.NonBlockingChangeRequest): the hive records such a
// request as approve, so the person reading the review must not be left to
// guess whether the ask blocks the merge (hivecommons/hive#29138 — a
// maintainer who could not tell handed the hive the change as `/hive note`
// work instead of approving).
const nonBlockingChangeRequestNote = "\n\nHive note: every change requested above is rated low or info, which this hive records as a non-blocking note on a pull request it did not author: nothing requested here blocks the merge. Approving or merging as-is is fine; the notes still stand and can be handled in a follow-up."

// nonBlockingChangeRequestNoteLead is the note's opening words, so a body
// that already carries it (a refreshed decision review) is not given a
// second copy.
const nonBlockingChangeRequestNoteLead = "Hive note: every change requested above"

// appendNonBlockingChangeRequestNote appends nonBlockingChangeRequestNote to
// body when req's reports ask for changes and none of them blocks: every
// changes_requested perspective is a non-blocking change request (all in-scope
// findings low or info under review.severity.block_at), no perspective is
// requires_human or reject, and the PR is not the hive's own (on a
// hive-authored PR the hive's fixer acts on the request, so it does block).
// The review must be posted as a COMMENT: a REQUEST_CHANGES the repository
// asked for (review_event: request_changes) is deliberately blocking, and an
// approve carries no request. Anything unreadable keeps today's body — the
// note is wording, never worth a wrong promise, so every failure path fails
// closed to no note.
func (c *Client) appendNonBlockingChangeRequestNote(ctx context.Context, req ReviewRequest, body, apiEvent string) string {
	if c == nil || c.client == nil || strings.TrimSpace(body) == "" || apiEvent != "COMMENT" {
		return body
	}
	if strings.Contains(body, nonBlockingChangeRequestNoteLead) {
		return body
	}
	// A decision question asks a person something; saying "nothing requested
	// here blocks the merge" would answer it.
	if strings.Contains(req.Body, reviewDecisionQuestionMarker) {
		return body
	}
	raw := strings.TrimSpace(req.Report)
	if raw == "" {
		return body
	}
	reports, err := review.ValidateReportsFor([]byte(raw), c.perspectivesForRepo(req.Repo))
	if err != nil {
		return body
	}
	requested, nonBlocking := 0, 0
	for _, r := range reports {
		switch r.Verdict {
		case review.VerdictApprove:
			continue
		case review.VerdictChangesRequested:
			requested++
			// Authorship is settled from the PR below, never from the
			// reviewer's own JSON (the relay stamps hive_authored when it
			// records; the raw report the watcher parses claims nothing).
			r.HiveAuthored = false
			if review.NonBlockingChangeRequest(r, c.reviewBlockAt()) {
				nonBlocking++
			}
		default:
			// requires_human or reject: something in this review does block.
			return body
		}
	}
	if requested == 0 || requested != nonBlocking {
		return body
	}
	if c.reviewPostedOnHivePR(ctx, req.Repo, req.Number) {
		return body
	}
	return body + nonBlockingChangeRequestNote
}

// reviewPostedOnHivePR reports whether repo#number is a PR the hive itself
// authored (its App login or author/hive label). Unreadable fails true: the
// note must never claim a request does not block on the hive's own PR, where
// the fixer acts on it.
func (c *Client) reviewPostedOnHivePR(ctx context.Context, repo string, number int) bool {
	owner, repoName := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:review_nonblocking_note"), owner, repoName, number)
	if err != nil || pr == nil {
		return true
	}
	return c.isHiveAccount(pr.GetUser()) || labelPresent(labelNames(pr.Labels), authorkind.Hive.Label())
}
