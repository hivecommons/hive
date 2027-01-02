package dashboard

import (
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The offer ladder's reading of a standing owner direction
// (hivecommons/hive#25980).
//
// The stage derivation decides whether an owner direction makes an issue
// work (pkg/github's withStandingDirection) and books it on the issue's
// stage record. The ladder reads that record, never a second copy of the
// rule, so the board and the lane cannot disagree: while the record says a
// direction stands (stagelabels.Record.StandingDirectionAt), the gates that
// only restate what the owner already knew when they gave it step aside:
//
//   - the tracker hold (a parent with an open sub-issue is still held for
//     its children: the direction does not make the parent their work);
//   - a no_work_needed verdict recorded before the direction;
//   - a merged-pull-request claim whose evidence is older than the direction
//     (IssueClaim.PredatesDirection), including a verified verdict citing one;
//   - the issue-churn hold, whose question ("what is left?") the direction
//     answers for every pull request opened before it (IssueChurn.Since):
//     pull requests opened after the direction count toward a new hold;
//   - the hive/partially-addressed label, whose question ("what remains?")
//     the direction answers the same way (partialRemainderRefusal).
//
// Everything newer than the direction still withholds, and so does every
// gate that is about now rather than about history: a hold, an open pull
// request, a live claim, an umbrella or owner-only issue, dependencies, the
// repository gates. With no standing direction every gate is exactly as it
// was.

// standingDirectionAt is when the owner direction standing on the issue was
// recorded, from the stage record the issue stage sweep keeps; zero when
// the issue has none, when a pull request opened after it has already
// covered the issue, or before the sweep has read the direction.
func (h *ContributeWSHub) standingDirectionAt(repoFull string, number int) time.Time {
	if h == nil || h.server == nil || repoFull == "" || number <= 0 {
		return time.Time{}
	}
	store := h.server.stageStoreOrShared()
	if store == nil {
		return time.Time{}
	}
	rec, _ := store.Get(stagelabels.Key(repoFull, number))
	return rec.StandingDirectionAt()
}

// trackerHoldFor is the tracker rule both offer paths apply
// (contributeTrackerHoldFor) with the owner direction read in: a flagged
// tracker the owner gave a standing direction on is work, so the flag no
// longer holds it, while a parent with open sub-issues stays held for them
// whatever was said.
func (h *ContributeWSHub) trackerHoldFor(repoFull string, number int, issue map[string]any) contributeTrackerHold {
	hold := contributeTrackerHoldFor(issue)
	if !hold.held || h.standingDirectionAt(repoFull, number).IsZero() {
		return hold
	}
	if open := childrenFromIssueMap(issue).Open(); open > 0 {
		return contributeTrackerHold{held: true, openSubIssues: open}
	}
	return contributeTrackerHold{}
}

// noWorkVerdictPredatesDirection reports whether the live no_work_needed
// verdict on key was recorded before the owner direction at directionAt: a
// verdict that said "nothing to do" before the owner said what to do does
// not withhold the issue. A verdict recorded after the direction does.
func (h *ContributeWSHub) noWorkVerdictPredatesDirection(key string, directionAt time.Time) bool {
	if h == nil || directionAt.IsZero() {
		return false
	}
	rec, ok := h.noWorkVerdictRecordKey(key)
	return ok && rec.RecordedAt.Before(directionAt)
}

// claimPredatesDirection reports whether a merged-pull-request claim (a
// merged fix the scan found, or a verified no_work_needed verdict citing
// one) is older than the owner direction at directionAt, so it no longer
// withholds the issue. An open pull request's claim always withholds: a
// pull request is on the issue right now, whenever it was opened.
func claimPredatesDirection(claim ghpkg.IssueClaim, directionAt time.Time) bool {
	return claim.MergedPR && claim.PredatesDirection(directionAt)
}

// Owner directions are free text. Match close instructions at word
// boundaries, and let explicit instructions to keep working take precedence.
var (
	closeDirection    = regexp.MustCompile(`(^|[.!?;] )close([.!?;]|$)|\bplease close\b|\bclose (this|the (issue|checklist)|it|as)\b|\bcan be closed\b`)
	keepOpenDirection = regexp.MustCompile(`\b(do not|don't|never|not ready to|cannot|can't|should not|shouldn't) close\b|\bkeep (it |this |the issue )?open\b`)
	noRemainingWork   = regexp.MustCompile(`\bno (other |further |more |additional )?work remains\b`)
)

// issueRequiresCloseCapability names work whose intended terminal action is an
// issue close. Ordinary implementation issues remain compatible with the
// current task token tiers.
func issueRequiresCloseCapability(labels []string, direction string) bool {
	decision := strings.ToLower(strings.Join(strings.Fields(direction), " "))
	if decision != "" {
		remaining := noRemainingWork.ReplaceAllString(decision, "")
		return !keepOpenDirection.MatchString(decision) &&
			!strings.Contains(remaining, "work remains") && closeDirection.MatchString(decision)
	}

	for _, label := range labels {
		if hasLabelFold(verifiedDoneLabels, label) {
			return true
		}
	}
	return false
}

// issueRequiresCloseCapabilityForDirection preserves a standing owner
// direction's override. If an older enumeration did not carry the direction
// text, it fails closed because the terminal action is unknowable.
func issueRequiresCloseCapabilityForDirection(labels []string, direction string, directionAt time.Time) bool {
	if strings.TrimSpace(direction) == "" && !directionAt.IsZero() {
		return true
	}
	return issueRequiresCloseCapability(labels, direction)
}

// issueRequiresCloseCapabilityForHub includes the configured already-done
// label in the close-terminal classification.
func issueRequiresCloseCapabilityForHub(hub config.HubConfig, labels []string, direction string, directionAt time.Time) bool {
	if strings.TrimSpace(direction) != "" || !directionAt.IsZero() {
		return issueRequiresCloseCapabilityForDirection(labels, direction, directionAt)
	}
	alreadyDone := hub.ContributeAlreadyDoneLabelOrDefault()
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), alreadyDone) {
			return true
		}
	}
	return issueRequiresCloseCapabilityForDirection(labels, direction, directionAt)
}

// closeCapabilityRequired classifies with the current hub configuration.
func (h *ContributeWSHub) closeCapabilityRequired(labels []string, direction string, directionAt time.Time) bool {
	hub := config.HubConfig{}
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		hub = h.server.deps.Config.HubView()
	}
	return issueRequiresCloseCapabilityForHub(hub, labels, direction, directionAt)
}

// closeCapabilitySkipLabels keeps verified-done work eligible for the
// close-permission gate instead of treating its label as a skip.
func closeCapabilitySkipLabels(hub config.HubConfig, subject contributeSkipSubject) []string {
	labels := subject.labels
	alreadyDone := hub.ContributeAlreadyDoneLabelOrDefault()
	if !issueRequiresCloseCapabilityForHub(hub, labels, "", time.Time{}) {
		return labels
	}
	labels = make([]string, 0, len(subject.labels))
	for _, label := range subject.labels {
		if !strings.EqualFold(strings.TrimSpace(label), alreadyDone) {
			labels = append(labels, label)
		}
	}
	return labels
}
