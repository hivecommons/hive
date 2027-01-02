package github

// Waiting on input: a `blocked` issue whose blocker is data, not a decision
// (hivecommons/hive#22011, item 1 of #22002).
//
// A data-blocked issue used to share `needs-human` with a decision-blocked
// one, so it re-entered the decision queue every pass, a delegated decision
// cleared the label, and the scanner re-applied it because the data was
// still missing (seen twice in 15h on hivecommons/hive#21472, which waits on
// an attached `c1-real.json` scorecard). The artifact form of the blocked-on
// marker, `<!-- hive:blocked-on artifact=<file name> -->`, names a checkable
// predicate instead: the issue is parked `blocked` (filtered, no stage, no
// claim, not Needs human, so out of the decision queue) and the relay refuses
// an agent's `needs-human` on it while the predicate is unmet. A wait on a
// missing file is a hold, not a block (hivecommons/hive#29179): the blocked
// sweep moves a hive-applied one once onto the `hold` label with the file's
// name recorded (blocked_wait_hold.go), and lifts its own hold once a
// comment after the marker links a file with that exact name (a GitHub
// attachment or a release asset) — recheckHeldArtifacts, the same
// lift-by-itself the predicate always promised. A `needs-human` a person
// applied is never touched.

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// BlockedKindArtifact names the waiting-on-input form of the blocked-on
// marker.
const BlockedKindArtifact = "artifact"

// blockedArtifactMarkerRE matches `<!-- hive:blocked-on artifact=NAME -->`.
// NAME is one plain file name, so the predicate stays a single exact match.
var blockedArtifactMarkerRE = regexp.MustCompile(`<!--\s*hive:blocked-on\s+` + BlockedKindArtifact + `=([A-Za-z0-9][A-Za-z0-9_.-]{0,127})\s*-->`)

// blockedArtifactURLRE finds the links a comment carries.
var blockedArtifactURLRE = regexp.MustCompile("https?://[^\\s<>()\\[\\]\"'`]+")

// blockedArtifactReasonPrefix opens the enumeration's filtered reason for a
// block that waits on an artifact: "blocked waiting-on artifact: <name>". It
// starts with the blocked prefix (IsBlockedIssueReason) but never with
// "blocked on " or "blocked owner-action", so neither the PR/issue nor the
// owner-action readers take it.
const blockedArtifactReasonPrefix = blockedFilterReasonPrefix + " waiting-on " + BlockedKindArtifact + ": "

// BlockedArtifactMarker renders the marker that says a `blocked` issue waits
// on an attached file named name.
func BlockedArtifactMarker(name string) string {
	return "<!-- hive:blocked-on " + BlockedKindArtifact + "=" + strings.TrimSpace(name) + " -->"
}

// ParseBlockedArtifactMarker returns the file name the first artifact marker
// in text waits on.
func ParseBlockedArtifactMarker(text string) (string, bool) {
	m := blockedArtifactMarkerRE.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// ParseBlockedArtifactReason reads an artifact filtered reason back into the
// file name.
func ParseBlockedArtifactReason(reason string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), blockedArtifactReasonPrefix)
	rest = strings.TrimSpace(rest)
	return rest, ok && rest != ""
}

// hasOtherBlockedOnMarker reports whether text carries a PR, issue,
// owner-action or outside-event blocked-on marker; one of those, when
// newer, replaces an artifact wait.
func hasOtherBlockedOnMarker(text string) bool {
	if _, _, ok := ParseBlockedOnMarker(text); ok {
		return true
	}
	if _, _, ok := parseBlockedOnIssueMarker(text); ok {
		return true
	}
	if _, ok := ParseBlockedOwnerMarker(text); ok {
		return true
	}
	_, _, ok := ParseBlockedOutsideEventMarker(text)
	return ok
}

// artifactLinked reports whether text links a file named name: a URL whose
// last path segment is name (case-insensitive), as a GitHub attachment or a
// release asset reads. Markers are ignored, so the waiting marker itself
// never satisfies its own predicate.
func artifactLinked(text, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, raw := range blockedArtifactURLRE.FindAllString(stripMarkerComments(text), -1) {
		raw = strings.TrimRight(raw, ".,;:!?")
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		p := u.EscapedPath()
		if unescaped, err := url.PathUnescape(p); err == nil {
			p = unescaped
		}
		if strings.EqualFold(path.Base(p), name) {
			return true
		}
	}
	return false
}

var markerCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)

func stripMarkerComments(text string) string { return markerCommentRE.ReplaceAllString(text, " ") }

// artifactLinkedIn reports whether any of bodies links name.
func artifactLinkedIn(bodies []string, name string) bool {
	for _, b := range bodies {
		if artifactLinked(b, name) {
			return true
		}
	}
	return false
}

// blockedArtifactWait reads what a blocked issue waits on from its body and
// its comments (oldest first): the newest blocked-on marker in the comments
// wins, whatever its form; the body's artifact marker applies when no comment
// carries one. ok is false when the issue does not wait on an artifact;
// landed is true when a comment after the marker links the file.
func blockedArtifactWait(body string, comments []string) (name string, landed, ok bool) {
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if hasOtherBlockedOnMarker(c) {
			return "", false, false
		}
		if n, found := ParseBlockedArtifactMarker(c); found {
			return n, artifactLinkedIn(comments[i+1:], n), true
		}
	}
	if hasOtherBlockedOnMarker(body) {
		return "", false, false
	}
	if n, found := ParseBlockedArtifactMarker(body); found {
		return n, artifactLinkedIn(comments, n), true
	}
	return "", false, false
}

// blockedArtifactLandedNote is the note the sweep posts when the artifact
// lands and the block lifts.
func blockedArtifactLandedNote(name string) string {
	return blockedUnblockedMarker + "\nUnblocked: `" + name + "` is attached. This issue is actionable again."
}

// settleBlockedArtifactWait settles a blocked target whose newest marker
// waits on a missing file. The file landed: the wait is over, the label
// comes off with one unblocked note and the next enumeration stages the
// issue 010 again. The file has not landed: the wait is a hold, not a block
// (hivecommons/hive#29179), like a date, an outside event or an owner's
// action — the move records the file's name as the reason, and
// recheckHeldArtifacts lifts the hive's own hold once a comment links it,
// the same lift-by-itself the artifact marker always promised
// (hivecommons/hive#22011). Only a pass that read the comments moves it
// (scanned); a person's block, a gate refusal or an ops-tracking checklist
// keeps today's quiet wait. Neither path lifts a block as marker-less, and
// neither ever touches `needs-human`.
func (c *Client) settleBlockedArtifactWait(ctx context.Context, t blockedIssueTarget, name string, landed, scanned bool, res *BlockedIssueResult, logger *slog.Logger) {
	if landed {
		reconcileBlockedArtifact(ctx, c, t, name, res, logger)
		return
	}
	// The scan that read the comments already told the waiting-label sync
	// this issue waits on no open PR, whatever the move does here.
	if scanned && !t.opsTracking {
		c.holdBlockedWait(ctx, t, BlockedKindArtifact, name, time.Time{}, res, logger)
	}
	stripBlockedHelpWanted(ctx, c, t, res, logger)
}

// reconcileBlockedArtifact lifts a block that waited on an artifact whose
// file has landed.
func reconcileBlockedArtifact(ctx context.Context, c *Client, t blockedIssueTarget, name string, res *BlockedIssueResult, logger *slog.Logger) {
	if err := c.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock failed", "repo", t.repo, "issue", t.number, "error", err)
		return
	}
	c.postUnblockedNote(ctx, t.repo, t.number, blockedArtifactLandedNote(name), logger)
	res.Unblocked++
	logger.Info("blocked sweep: issue unblocked", "repo", t.repo, "issue", t.number, "artifact", name)
}

// waitingOnInputRefusal refuses an agent's `needs-human` on an issue that is
// `blocked` waiting on an artifact that has not landed: the block already
// keeps it out of the pipeline, and re-parking it on a person re-opens the
// decision queue a delegated decision just cleared (hivecommons/hive#21472).
// A lookup failure is returned so the caller retries.
func (c *Client) waitingOnInputRefusal(ctx context.Context, repo string, number int, add []string) (string, bool, error) {
	if number <= 0 || !labelPresent(add, issueNeedsHumanLabel) {
		return "", false, nil
	}
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return "", false, fmt.Errorf("checking blocked-on artifact: %w", err)
	}
	if !hasBlockedLabel(extractLabels(issue.Labels)) {
		return "", false, nil
	}
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil {
		return "", false, err
	}
	bodies := make([]string, 0, len(comments))
	for _, cm := range comments {
		bodies = append(bodies, cm.GetBody())
	}
	artifact, landed, ok := blockedArtifactWait(issue.GetBody(), bodies)
	if !ok || landed {
		return "", false, nil
	}
	return fmt.Sprintf("%s#%d is `%s` waiting on input: `%s` has not been attached yet. "+
		"The hive ends this wait by itself once a comment links that file (the block lifts, or the hold it becomes), so there is no decision for a person to make; "+
		"do not add `%s`. Leave the issue as it is.",
		repo, number, BlockedLabel, artifact, issueNeedsHumanLabel), true, nil
}
