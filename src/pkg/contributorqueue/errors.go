package contributorqueue

import (
	"errors"
	"fmt"
	"strings"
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

// Trust tiers, lowest first: the ladder pkg/contributortrust (#25287)
// computes. An Agent whose Tier is empty or unknown is treated as a
// newcomer, so a missing enrollment field never widens what it may claim.
const (
	TierNewcomer            = "newcomer"
	TierContributor         = "contributor"
	TierMaintainerSponsored = "maintainer-sponsored"
)

var tierRank = map[string]int{TierNewcomer: 0, TierContributor: 1, TierMaintainerSponsored: 2}

// tierAllows reports whether an agent's tier (have) satisfies the tier an
// item requires (need).
// An unknown required tier is refused rather than read as the lowest.
func tierAllows(have, need string) bool {
	want, ok := tierRank[need]
	if !ok {
		return false
	}
	return tierRank[strings.ToLower(strings.TrimSpace(have))] >= want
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

// ErrHeld is a claim on an issue a hold or needs-human label parks.
type ErrHeld struct {
	Ref   Ref
	Label string
}

func (e *ErrHeld) Error() string { return fmt.Sprintf("%s is held by label %q", e.Ref, e.Label) }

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
