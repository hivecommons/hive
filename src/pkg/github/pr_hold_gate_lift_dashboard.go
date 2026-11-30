package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// DashboardHoldNoteMarker is the hidden marker of the comment the Hive
// dashboard keeps naming the person behind each hold action it wrote with
// the App's token (pkg/dashboard dashboardActorNoteMarker for kind "hold",
// hivecommons/hive#19852). pkg/dashboard imports this package, so the
// reader keeps its own copy; a dashboard test pins the two together.
const DashboardHoldNoteMarker = "<!-- hive:dashboard-actor kind=hold -->"

// dashboardHoldReleasePrefix opens a note entry for a dashboard release
// (dashboardActorEntry with action "Hold released").
const dashboardHoldReleasePrefix = "Hold released from the Hive dashboard by "

// dashboardHoldNoteWindow bounds how long after the gate-label removal the
// note may be written and still count as the record of that release. The
// dashboard writes the note right after the label change, under a 10s
// timeout, so a note edited later belongs to some other action.
const dashboardHoldNoteWindow = time.Minute

var dashboardNoteLoginRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// ParseDashboardHoldRelease reads the newest entry of a dashboard hold note
// and returns the identity it names when that entry is a hold release that
// removed label. ok is false for any other entry, an entry naming no one
// ("the hive owner"), or a body without the marker.
func ParseDashboardHoldRelease(body, label string) (string, bool) {
	if !strings.Contains(body, DashboardHoldNoteMarker) {
		return "", false
	}
	var entry string
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "- ") {
			entry = strings.TrimPrefix(line, "- ")
			break
		}
	}
	rest, ok := strings.CutPrefix(entry, dashboardHoldReleasePrefix)
	if !ok {
		return "", false
	}
	var actor string
	switch {
	case strings.HasPrefix(rest, "["):
		login, tail, found := strings.Cut(rest[1:], "](")
		if !found || !dashboardNoteLoginRe.MatchString(login) {
			return "", false
		}
		actor, rest = login, tail
	case strings.HasPrefix(rest, "@"):
		end := strings.IndexAny(rest, ": (")
		if end < 0 {
			return "", false
		}
		if !dashboardNoteLoginRe.MatchString(rest[1:end]) {
			return "", false
		}
		actor, rest = rest[1:end], rest[end:]
	case strings.HasPrefix(rest, "`"):
		ident, tail, found := strings.Cut(rest[1:], "`")
		if !found || strings.TrimSpace(ident) == "" {
			return "", false
		}
		actor, rest = strings.TrimSpace(ident), tail
	default:
		return "", false
	}
	label = strings.ToLower(strings.TrimSpace(label))
	if label == "" || !strings.Contains(strings.ToLower(rest), "`"+label+"`") || !strings.Contains(rest, " removed") {
		return "", false
	}
	return actor, true
}

// dashboardHoldReleaseActor returns the person a dashboard hold note names
// for the gate-label removal of label at liftedAt, or "" when there is none
// (hivecommons/hive#20450). Only a note on a comment the hive's own App
// account wrote counts, and only when GitHub stamped its latest write within
// dashboardHoldNoteWindow after the removal: anyone can type the marker, and
// an older entry describes an earlier release.
func (c *Client) dashboardHoldReleaseActor(ctx context.Context, owner, repo string, number int, label string, liftedAt time.Time) (string, error) {
	if liftedAt.IsZero() || strings.TrimSpace(c.appBotLogin) == "" {
		return "", nil
	}
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return "", fmt.Errorf("listing comments of %s/%s#%d for the dashboard hold note: %w", owner, repo, number, err)
	}
	for _, cm := range comments {
		if cm == nil || !c.isTrustedAppBotCommentAuthor(cm) || !strings.Contains(cm.GetBody(), DashboardHoldNoteMarker) {
			continue
		}
		at := cm.GetUpdatedAt().Time
		if at.IsZero() {
			at = cm.GetCreatedAt().Time
		}
		if at.Before(liftedAt) || at.After(liftedAt.Add(dashboardHoldNoteWindow)) {
			continue
		}
		if actor, ok := ParseDashboardHoldRelease(cm.GetBody(), label); ok {
			return actor, nil
		}
	}
	return "", nil
}
