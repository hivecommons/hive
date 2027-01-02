package contributorqueue

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/contributortrust"
	"github.com/hivecommons/hive/pkg/hivelitequeue"
)

// ErrClaimed is a claim on an issue someone else holds.
type ErrClaimed struct {
	Ref    Ref
	Holder string
}

func (e *ErrClaimed) Error() string {
	return fmt.Sprintf("%s is already claimed by %s", e.Ref, e.Holder)
}

// ErrNoClaim is a heartbeat, submit, release or blocked report for an issue
// the agent does not hold.
type ErrNoClaim struct {
	Ref   Ref
	Agent string
}

func (e *ErrNoClaim) Error() string {
	return fmt.Sprintf("%s holds no live claim on %s", e.Agent, e.Ref)
}

// ErrClaimCap is a claim past the agent's live-claim cap.
type ErrClaimCap struct {
	Agent string
	Cap   int
}

func (e *ErrClaimCap) Error() string {
	return fmt.Sprintf("%s already holds %d live claims; release or submit one first", e.Agent, e.Cap)
}

// ErrRepoNotGranted is a claim in a repository the agent's enrollment does
// not list.
type ErrRepoNotGranted struct {
	Agent string
	Repo  string
}

func (e *ErrRepoNotGranted) Error() string {
	return fmt.Sprintf("%s is not enrolled for %s", e.Agent, e.Repo)
}

// Trust tiers, lowest first. pkg/contributortrust owns the ladder, the claim
// caps and which issue labels need which tier; these are its names as Agent
// and Task spell them.
const (
	TierNewcomer            = string(contributortrust.TierNewcomer)
	TierContributor         = string(contributortrust.TierContributor)
	TierMaintainerSponsored = string(contributortrust.TierMaintainerSponsored)
)

// tierOf reads an Agent's tier. Empty or unknown is a newcomer, so a missing
// enrollment field never widens what an agent may claim; revoked stays
// revoked, which satisfies no requirement.
func tierOf(name string) contributortrust.Tier {
	if strings.EqualFold(strings.TrimSpace(name), string(contributortrust.TierRevoked)) {
		return contributortrust.TierRevoked
	}
	tier, err := contributortrust.ParseTier(name)
	if err != nil {
		return contributortrust.TierNewcomer
	}
	return tier
}

// tierAllows reports whether an agent's tier (have) satisfies the tier an
// item requires (need).
// An unknown required tier is refused rather than read as the lowest.
func tierAllows(have, need string) bool {
	want, err := contributortrust.ParseTier(need)
	return err == nil && tierOf(have).AtLeast(want)
}

// ErrTier is a claim on an issue that needs a higher trust tier than the
// agent's enrollment grants.
type ErrTier struct {
	Ref      Ref
	Agent    string
	Have     string
	Required string
}

func (e *ErrTier) Error() string {
	have := e.Have
	if have == "" {
		have = TierNewcomer
	}
	return fmt.Sprintf("%s needs trust tier %s; %s is %s", e.Ref, e.Required, e.Agent, have)
}

// ErrNoteRequired is a claim that must say why the issue is ready to work
// (contributortrust.ClaimNeedsNote) and did not.
type ErrNoteRequired struct{ Ref Ref }

func (e *ErrNoteRequired) Error() string {
	return fmt.Sprintf("%s is not triaged: the claim needs a note saying why the issue is ready to work", e.Ref)
}

// ErrClosed is a claim on an issue that is no longer open.
type ErrClosed struct{ Ref Ref }

func (e *ErrClosed) Error() string { return fmt.Sprintf("%s is closed", e.Ref) }

// ErrNoIssue is a reference that names no issue an agent can work: nothing
// there, a pull request, or an issue that moved to another repository.
type ErrNoIssue struct {
	Ref    Ref
	Reason string
}

func (e *ErrNoIssue) Error() string { return fmt.Sprintf("%s: %s", e.Ref, e.Reason) }

// ErrRepoReadOnly is a write on a repository where the hive's operator has
// switched off writes like it.
type ErrRepoReadOnly struct {
	Repo   string
	Reason string
}

func (e *ErrRepoReadOnly) Error() string {
	return fmt.Sprintf("no contributor writes on %s: %s", e.Repo, e.Reason)
}

// ErrHeld is a claim on an issue a hold or needs-human label parks.
type ErrHeld struct {
	Ref   Ref
	Label string
}

func (e *ErrHeld) Error() string { return fmt.Sprintf("%s is held by label %q", e.Ref, e.Label) }

// ErrBlocked is a claim on an issue the `blocked` label parks: it waits on
// something no claim here can move (an outside event, another item, a
// person's lift). The hive's blocked sweep lifts the label when the wait
// settles — for an outside event, on its recheck date — and a person may
// lift it at any time.
type ErrBlocked struct {
	Ref   Ref
	Label string
}

func (e *ErrBlocked) Error() string {
	return fmt.Sprintf("%s is blocked by label %q; the hive or a person lifts it when what it waits on settles", e.Ref, e.Label)
}

// ErrNotApproved is a claim on an issue without approved-direction when the
// service requires it.
type ErrNotApproved struct{ Ref Ref }

func (e *ErrNotApproved) Error() string {
	return fmt.Sprintf("%s has no %s label; a maintainer adds it, the contributor MCP never does", e.Ref, ApprovedDirectionLabel)
}

// ErrPR is a PR submit_work refuses.
type ErrPR struct {
	URL    string
	Reason string
}

func (e *ErrPR) Error() string { return fmt.Sprintf("pull request %s: %s", e.URL, e.Reason) }

// ErrBadReason is a report_blocked reason outside the enum.
var ErrBadReason = errors.New("contributorqueue: reason must be one of missing-info, needs-decision, infra, quota-frozen, duplicate")

// IsRefusal reports whether err is this package saying no to the caller (a
// claim someone else holds, a tier, a cap, a bad PR), as opposed to a store
// or relay failure. A refusal's text is written for the agent to read.
func IsRefusal(err error) bool {
	if errors.Is(err, ErrBadReason) || errors.Is(err, ErrBadAgentID) {
		return true
	}
	return errors.As(err, new(*ErrClaimed)) || errors.As(err, new(*ErrNoClaim)) ||
		errors.As(err, new(*ErrClaimCap)) || errors.As(err, new(*ErrRepoNotGranted)) ||
		errors.As(err, new(*ErrTier)) || errors.As(err, new(*ErrNoteRequired)) ||
		errors.As(err, new(*ErrClosed)) || errors.As(err, new(*ErrNoIssue)) ||
		errors.As(err, new(*ErrRepoReadOnly)) || errors.As(err, new(*ErrHeld)) ||
		errors.As(err, new(*ErrBlocked)) ||
		errors.As(err, new(*ErrNotApproved)) || errors.As(err, new(*ErrPR)) ||
		errors.As(err, new(*ErrIllegalTransition)) || errors.As(err, new(*ErrSpokeExcluded)) ||
		errors.As(err, new(*ErrLeaseElsewhere)) || errors.As(err, new(*hivelitequeue.ErrNotOffered))
}
