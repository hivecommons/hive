package github

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The pure decision rules of the clanker-requested policy
// (hivecommons/hive#23935). DecideClankerRequested turns one PR's facts, the
// approval answer, the relay answer and the repository's mode-entry time
// into one outcome. It performs no I/O, so the whole state model of the
// spec (modes, the entry boundary, releases, reopens, gaining and losing
// approval, report scoping) is testable in one table.

// ClankerReason is one recorded reason an approval source did not approve
// the author. The set is fixed by the spec.
type ClankerReason string

const (
	// ClankerReasonNoAssociation: the author's GitHub association with the
	// repository is not in the trusted set, and the author is not a trusted
	// reporter.
	ClankerReasonNoAssociation ClankerReason = "no_association"
	// ClankerReasonNoProfile: the author has no contributor profile.
	ClankerReasonNoProfile ClankerReason = "no_profile"
	// ClankerReasonLoginUnverified: the author's contributor profile has not
	// proven it owns this GitHub login.
	ClankerReasonLoginUnverified ClankerReason = "login_unverified"
	// ClankerReasonTierNotApproved: the author's tier is not in the
	// repository's approved tier set.
	ClankerReasonTierNotApproved ClankerReason = "tier_not_approved"
	// ClankerReasonContributorRevoked: the author's contributor profile is
	// revoked.
	ClankerReasonContributorRevoked ClankerReason = "contributor_revoked"
	// ClankerReasonNotOnAccountList: the author's account is not on the
	// approved account list.
	ClankerReasonNotOnAccountList ClankerReason = "not_on_account_list"
)

// ClankerReasonsText renders the reason codes for an audit row.
func ClankerReasonsText(reasons []ClankerReason) string {
	parts := make([]string, 0, len(reasons))
	for _, r := range reasons {
		parts = append(parts, string(r))
	}
	return strings.Join(parts, ",")
}

// ClankerApproval is the answer to "is this author approved for this
// repository, and if not, why". Any one source approving makes Approved
// true; Reasons carries why each source failed, in a fixed order.
type ClankerApproval struct {
	Approved bool
	Reasons  []ClankerReason
	// Failed reports that the check itself could not be completed (a GitHub
	// or registry error). A failed check approves nobody and defers the
	// decision: the policy takes no action it cannot explain.
	Failed bool
}

// ClankerApprovalFunc answers the approval question for one author on one
// repository. association is GitHub's author_association spelling.
type ClankerApprovalFunc func(repo, login string, id int64, association string) (ClankerApproval, error)

// ClankerEvent is what triggered this evaluation.
type ClankerEvent string

const (
	// ClankerEventPoll is the governor poll, the backstop path.
	ClankerEventPoll ClankerEvent = "poll"
	// ClankerEventOpened is a pull-request opened delivery.
	ClankerEventOpened ClankerEvent = "opened"
	// ClankerEventReopened is a pull-request reopened delivery.
	ClankerEventReopened ClankerEvent = "reopened"
)

// ClankerPRFacts is what the decision knows about one PR. The executor
// gathers them lazily: the expensive halves (comments, issue events) are
// only fetched once the cheap checks have failed to settle the outcome.
type ClankerPRFacts struct {
	Repo        string
	Number      int
	AuthorLogin string
	AuthorID    int64
	// AuthorType is the GitHub account type ("User", "Bot").
	AuthorType  string
	Association string
	// OpenedAt is when the PR was last opened or reopened. A reopen counts
	// as a new PR: it is handled as if it were opened at the moment of the
	// reopen.
	OpenedAt time.Time
	Event    ClankerEvent
	// HasReopen reports whether the PR's history shows a reopen, and
	// ReopenedBy names the actor of the most recent one.
	HasReopen  bool
	ReopenedBy string
	ReopenedAt time.Time
	// ClosedByPolicy reports that the policy closed this PR before (the App
	// has posted its close notice).
	ClosedByPolicy bool
	HasParkNotice  bool
	HasCloseNotice bool
	// Labelled reports whether the PR currently carries the policy label.
	Labelled bool
	Draft    bool
	// HumanLabelRemoval reports that a person removed the policy label:
	// the permanent release.
	HumanLabelRemoval bool
	// SeenApproved reports that the author was evaluated as approved while
	// this PR was open. Losing approval never closes such a PR.
	SeenApproved bool
}

// ClankerOutcomeKind is what the executor should do with one PR.
type ClankerOutcomeKind string

const (
	ClankerOutcomeNone           ClankerOutcomeKind = "none"
	ClankerOutcomePark           ClankerOutcomeKind = "park"
	ClankerOutcomeClose          ClankerOutcomeKind = "close"
	ClankerOutcomeReclose        ClankerOutcomeKind = "reclose"
	ClankerOutcomeWouldClose     ClankerOutcomeKind = "would_close"
	ClankerOutcomeReleaseCleanup ClankerOutcomeKind = "release_cleanup"
	ClankerOutcomeDefer          ClankerOutcomeKind = "defer"
)

// ClankerOutcome is the decision's answer for one PR.
type ClankerOutcome struct {
	Kind    ClankerOutcomeKind
	Reasons []ClankerReason
}

// clankerAuthorIsHuman reports whether the author account is a person. A
// human-type account driven by an LLM is not exempt; a bot account is.
func clankerAuthorIsHuman(authorType string) bool {
	return !strings.EqualFold(strings.TrimSpace(authorType), "Bot")
}

// clankerReleased reports whether a person has permanently released this PR:
// a human removed the policy label, or someone other than the author (and
// other than the hive, which never reopens) reopened it after the policy
// closed it. A maintainer reopening a PR the policy did not close is not a
// release; that reopen is handled as a new PR instead.
func clankerReleased(f ClankerPRFacts) bool {
	if f.HumanLabelRemoval {
		return true
	}
	return f.ClosedByPolicy && f.HasReopen && f.ReopenedBy != "" &&
		!strings.EqualFold(strings.TrimSpace(f.ReopenedBy), strings.TrimSpace(f.AuthorLogin))
}

// DecideClankerRequested picks the outcome for one PR. entered is when the
// repository last entered the policy's current action (close or report);
// enteredOK is false when no entry was recorded, which reads as
// "every PR predates the entry" so the policy parks rather than closes.
func DecideClankerRequested(p config.ClankerPolicy, f ClankerPRFacts, a ClankerApproval, relay bool, entered time.Time, enteredOK bool) ClankerOutcome {
	if p.Action == config.ClankerActionOff {
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	if !clankerAuthorIsHuman(f.AuthorType) {
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	if relay {
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	if a.Failed {
		return ClankerOutcome{Kind: ClankerOutcomeDefer}
	}
	// A person's release is permanent: at most a cleanup of the hive's own
	// label, never another notice, park or close.
	if clankerReleased(f) {
		if f.Labelled {
			return ClankerOutcome{Kind: ClankerOutcomeReleaseCleanup}
		}
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	if a.Approved {
		// An approved author reopening a PR the policy closed gets the
		// hive's own label removed and normal review. A parked PR whose
		// author became approved stays parked: removing the label is a
		// person's decision.
		if f.Labelled && f.ClosedByPolicy && f.HasReopen &&
			strings.EqualFold(strings.TrimSpace(f.ReopenedBy), strings.TrimSpace(f.AuthorLogin)) {
			return ClankerOutcome{Kind: ClankerOutcomeReleaseCleanup}
		}
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	// The policy acted on this PR before and its label is gone: a person
	// released it (or its park was rolled back and re-run). Never act on it
	// again, whatever the wording says now.
	if !f.Labelled && (f.HasParkNotice || f.HasCloseNotice) {
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	// A PR the policy already parked stays parked: releasing it is a
	// person's decision, and close mode does not close what it parked (the
	// pre-entry backlog, or a PR parked by the safety limit). Report and off
	// leave it entirely alone.
	if f.Labelled && !f.ClosedByPolicy {
		switch p.Action {
		case config.ClankerActionPark, config.ClankerActionClose:
			return ClankerOutcome{Kind: ClankerOutcomePark, Reasons: a.Reasons}
		default:
			return ClankerOutcome{Kind: ClankerOutcomeNone}
		}
	}
	// Losing approval parks an open PR in park and close repositories and
	// leaves it alone in report and off repositories; it never closes, since
	// close would not have closed it.
	if f.SeenApproved {
		switch p.Action {
		case config.ClankerActionPark, config.ClankerActionClose:
			return ClankerOutcome{Kind: ClankerOutcomePark, Reasons: a.Reasons}
		default:
			return ClankerOutcome{Kind: ClankerOutcomeNone}
		}
	}
	// The author reopens their own policy-closed PR: the repository's
	// current action answers, without a second close notice.
	if f.ClosedByPolicy && f.HasReopen &&
		strings.EqualFold(strings.TrimSpace(f.ReopenedBy), strings.TrimSpace(f.AuthorLogin)) {
		switch p.Action {
		case config.ClankerActionClose:
			return ClankerOutcome{Kind: ClankerOutcomeReclose, Reasons: a.Reasons}
		case config.ClankerActionPark:
			return ClankerOutcome{Kind: ClankerOutcomePark, Reasons: a.Reasons}
		case config.ClankerActionReport:
			return ClankerOutcome{Kind: ClankerOutcomeWouldClose, Reasons: a.Reasons}
		default:
			return ClankerOutcome{Kind: ClankerOutcomeNone}
		}
	}
	afterEntry := enteredOK && !f.OpenedAt.Before(entered)
	switch p.Action {
	case config.ClankerActionClose:
		if afterEntry {
			return ClankerOutcome{Kind: ClankerOutcomeClose, Reasons: a.Reasons}
		}
		// Open before the repository entered close: today's park treatment.
		return ClankerOutcome{Kind: ClankerOutcomePark, Reasons: a.Reasons}
	case config.ClankerActionPark:
		return ClankerOutcome{Kind: ClankerOutcomePark, Reasons: a.Reasons}
	case config.ClankerActionReport:
		if afterEntry {
			return ClankerOutcome{Kind: ClankerOutcomeWouldClose, Reasons: a.Reasons}
		}
		return ClankerOutcome{Kind: ClankerOutcomeNone}
	}
	return ClankerOutcome{Kind: ClankerOutcomeNone}
}
