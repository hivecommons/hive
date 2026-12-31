package github

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// sharedCIMarkerRE matches the hidden marker a fix lane stamps on the single
// comment it leaves when hive-baseline-check.sh returns DEFER_TO_INCIDENT for
// a red PR: `<!-- hive-shared-ci-<n> -->`, where <n> is the [shared-ci]
// incident issue in the same repository (src/policies/defaults/*, #10441).
// .github/scripts/pr-auto-update.sh greps for the same marker when the
// incident closes.
var sharedCIMarkerRE = regexp.MustCompile(`<!-- hive-shared-ci-([1-9][0-9]*) -->`)

// newestSharedCIMarker returns the incident number named by the newest
// shared-CI marker in texts, which must be ordered oldest first (PR comments
// in creation order). Zero means no marker.
func newestSharedCIMarker(texts []string) int {
	newest := 0
	for _, text := range texts {
		for _, m := range sharedCIMarkerRE.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				newest = n
			}
		}
	}
	return newest
}

// redPRCommentTexts lists a red PR's comment bodies, oldest first, for the
// marker lookups that keep it out of the repair lists: the shared-CI
// incident marker (hivecommons/hive#10528) and the external-CI marker
// (hivecommons/hive#11609). One listing serves both. ok is false when the
// comments cannot be read; the PR then stays listed.
//
// hiveTexts are the bodies the hive's own accounts wrote. The transient-CI
// marker is read from those alone: it re-runs the failed jobs and holds the
// fix loop until they finish, so a comment from anyone else must not be able
// to spend Actions minutes or pause repairs (hivecommons/hive#17002 review).
// The shared-CI markers are read the same way, because the deferral they name
// is a wait reason that silences the stall fallback's needs-human escalation
// (hivecommons/hive#27868). A hive that cannot name its own accounts falls
// back to every body, as the other hive-authorship checks do.
func (c *Client) redPRCommentTexts(ctx context.Context, pr *PullRequest) (texts, hiveTexts []string, ok bool) {
	owner, repo := c.splitRepo(pr.Repo)
	ctx = WithRESTCaller(ctx, "hive:shared_ci_incident")
	comments, err := c.listIssueComments(ctx, owner, repo, pr.Number)
	if err != nil {
		c.logger.Debug("CI deferral marker lookup failed; PR stays in the repair list", "repo", pr.Repo, "pr", pr.Number, "error", err)
		return nil, nil, false
	}
	texts = make([]string, 0, len(comments))
	ownOnly := c.knowsOwnAccounts()
	for _, comment := range comments {
		texts = append(texts, comment.GetBody())
		if !ownOnly || c.isHiveAccount(comment.GetUser()) {
			hiveTexts = append(hiveTexts, comment.GetBody())
		}
	}
	return texts, hiveTexts, true
}

// sharedCIRerunAwaitGrace is how long after a [shared-ci] incident closes a
// PR deferred to it stays deferred while it waits for SweepSharedCIReruns
// to re-run its failed jobs. The sweep runs every 15 minutes
// (cmd/hive sharedCIRerunInterval); between the close and that re-run the
// head is still red only because of the incident, so handing it back to
// its author then posted a "the hive will not merge it until the head
// changes" nudge for a check the hive was about to re-run.
const sharedCIRerunAwaitGrace = 30 * time.Minute

// sharedCIIncidentState is one incident issue's state as one enrichment pass
// read it.
type sharedCIIncidentState struct {
	open bool
	// awaitingRerun is set for an incident closed as completed within
	// sharedCIRerunAwaitGrace: the rerun sweep has not had its turn yet.
	awaitingRerun bool
}

// openSharedCIIncident returns the shared-CI incident a red PR has already
// been deferred to, when that incident issue is still open; otherwise 0
// (hivecommons/hive#10528). texts are the PR's comment bodies, oldest first.
// A PR deferred to an open incident has no repair an agent can make, so the
// kick builders keep it out of their repair lists; once the incident closes
// the marker is stale and the PR is listed again. EnrichCIStatus passes only
// the hive's own comments (see redPRCommentTexts).
//
// A PR with no marker is held the same way when every check failing on its
// head is covered by an open tracker the shared-CI issue sweep owns and
// lists it on (sharedCIOwnedTrackerForPR, hivecommons/hive#27772): the
// tracker is the one fix task, so the PRs it lists are its to wait on, not
// one repair each. The tracker number then goes through the same state
// checks a marker's does.
//
// An incident closed as completed in the last sharedCIRerunAwaitGrace still
// defers the PR until the rerun sweep has stamped its
// `<!-- hive-shared-ci-rerun-<n> -->` marker: the red is the incident's
// until the failed jobs have run again on the repaired base. A
// not-planned close gets no re-run, so it releases the PR at once. Once the
// sweep has stamped that marker the deferral is lifted even while the
// incident stays open: the sweep re-runs a PR for an open incident only
// after its check passed on the base again, so a red that survives the
// re-run is the PR's own.
//
// Every lookup failure returns 0: listing a deferred PR costs one redundant
// triage, hiding a PR that is not deferred stalls it, so the error side is
// the listed side. states memoizes incident lookups for one enrichment
// pass, keyed "owner/repo#n", so N PRs deferred to one incident cost one
// issue GET.
func (c *Client) openSharedCIIncident(ctx context.Context, pr *PullRequest, texts []string, states map[string]sharedCIIncidentState) int {
	incident := newestSharedCIMarker(texts)
	if incident == 0 {
		incident = c.sharedCIOwnedTrackerForPR(pr)
	}
	if incident == 0 || sharedCIRerunStamped(texts, incident) {
		return 0
	}
	owner, repo := c.splitRepo(pr.Repo)
	ctx = WithRESTCaller(ctx, "hive:shared_ci_incident")
	key := fmt.Sprintf("%s/%s#%d", owner, repo, incident)
	state, known := states[key]
	if !known {
		issue, _, err := c.client.Issues.Get(ctx, owner, repo, incident)
		if err != nil {
			c.logger.Debug("shared-CI incident state lookup failed; PR stays in the repair list", "repo", pr.Repo, "pr", pr.Number, "incident", incident, "error", err)
			return 0
		}
		state.open = issue.GetState() == "open"
		if !state.open && issue.ClosedAt != nil && !strings.EqualFold(issue.GetStateReason(), "not_planned") {
			state.awaitingRerun = time.Since(issue.GetClosedAt().Time) < sharedCIRerunAwaitGrace
		}
		states[key] = state
	}
	if state.open {
		return incident
	}
	if state.awaitingRerun {
		return incident
	}
	return 0
}

// sharedCIRerunStamped reports whether the rerun sweep has already re-run
// this PR's failed jobs for incident (its `<!-- hive-shared-ci-rerun-<n> -->`
// marker is in texts).
func sharedCIRerunStamped(texts []string, incident int) bool {
	for _, text := range texts {
		for _, m := range sharedCIRerunMarkerRE.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil && n == incident {
				return true
			}
		}
	}
	return false
}

// sharedCIOwnedTrackerForPR returns the open [shared-ci] tracker the
// shared-CI issue sweep owns that holds this red PR without a marker
// (hivecommons/hive#27772): every check failing on its head must be covered
// by a remembered tracker (rememberSharedCITrackers, rebuilt each sweep
// pass) whose body lists the PR, and the PR must not close one of them —
// the fix itself stays in the repair lists while it is red. A check that
// fails on a credit line in the PR's own commit messages never counts as
// covered: only a rewrite of them, by whoever owns the branch, clears it,
// so the PR stays with its author (hivecommons/hive#29016). When several
// trackers cover the head's checks the lowest issue number is named. 0 when
// no tracker covers every failing check, when the PR has no failing checks
// to judge, or when nothing is remembered yet (a restart leaves the memory
// empty until the next sweep pass rebuilds it).
func (c *Client) sharedCIOwnedTrackerForPR(pr *PullRequest) int {
	if pr == nil || len(pr.FailingChecks) == 0 {
		return 0
	}
	c.sharedCITrackersMu.RLock()
	trackers := c.sharedCITrackers
	c.sharedCITrackersMu.RUnlock()
	if len(trackers) == 0 {
		return 0
	}
	// The tracker memory is keyed by the redMainRepoKey "owner/repo" form
	// (rememberSharedCITrackers reads the sweep's repo keys), while pr.Repo
	// carries the bare name enumeration stamps it with on a same-org hive
	// (config strips the org prefix from project.repos), so the PR side is
	// normalized through the same key or the hold never matches.
	repoKey := strings.ToLower(c.redMainRepoKey(pr.Repo))
	// The issues this PR closes, so the fix is never held on the tracker it
	// fixes: GitHub's closing references first, then the body's own closing
	// keywords (PRLinkViaFixes). A reference that only mentions the tracker
	// (Refs #N) does not close it and does not release the PR.
	closes := map[int]bool{}
	for _, li := range pr.LinkedIssues {
		if li.Number > 0 && c.sharedCIRefInRepo(li.Repo, repoKey) {
			closes[li.Number] = true
		}
	}
	for _, li := range pr.ReferencedIssues {
		if li.Number > 0 && li.Via == PRLinkViaFixes && c.sharedCIRefInRepo(li.Repo, repoKey) {
			closes[li.Number] = true
		}
	}
	best := 0
	for _, check := range pr.FailingChecks {
		check = strings.TrimSpace(check)
		if check == "" {
			continue
		}
		// A credit line is this PR's own commit messages: only a rewrite of
		// them clears it, by whoever owns the branch, so no tracker may hold
		// the PR for a repair that cannot come (hivecommons/hive#29016). The
		// PR stays with its author and its row names that person.
		if pr.FailsOnAICreditLine(check) {
			return 0
		}
		covered := 0
		for _, t := range trackers {
			if t.repo == repoKey && t.prs[pr.Number] && !closes[t.issue] && strings.EqualFold(t.check, check) {
				if covered == 0 || t.issue < covered {
					covered = t.issue
				}
			}
		}
		if covered == 0 {
			return 0
		}
		if best == 0 || covered < best {
			best = covered
		}
	}
	return best
}

// sharedCIRefInRepo reports whether a linked-issue reference's repo is the
// one named by repoKey (lower-cased "owner/repo"); an empty repo is a
// same-repo reference. The reference's repo is normalized through
// redMainRepoKey first, because the two sources disagree on the form:
// LinkedIssues carries the full GraphQL "owner/repo" name while
// ReferencedIssues carries the bare name enumeration stamps, and against one
// repoKey only a normalized comparison lets both release-on-close paths
// match.
func (c *Client) sharedCIRefInRepo(refRepo, repoKey string) bool {
	if strings.TrimSpace(refRepo) == "" {
		return true
	}
	return strings.ToLower(c.redMainRepoKey(refRepo)) == repoKey
}
