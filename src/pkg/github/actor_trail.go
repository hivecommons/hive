package github

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// Actor-trail recording (hivecommons/hive#22377 follow-up).
//
// The claim ledger already records who holds an item. The pipeline's middle
// stages are recorded on the same per-issue trail: a --parent or Spek child is
// "filed", and a PR that carries the consolidator credit is "consolidated"
// and "carried" onto every child it names. Recording is best-effort and never
// changes a create, a claim, a label or a merge decision; the ledger's
// in-memory record stands even when a persist fails, exactly like a claim.

type ActorTrailRecorder func(repo string, issue int, entry claims.TrailEntry)

// SetActorTrailRecorder installs the ledger writer the relay uses to record
// filed and consolidated stages. nil (the default) records nothing.
func (c *Client) SetActorTrailRecorder(fn ActorTrailRecorder) {
	if c == nil {
		return
	}
	c.actorTrail = fn
}

// recordActorTrail records one stage when a recorder is installed.
func (c *Client) recordActorTrail(repo string, issue int, entry claims.TrailEntry) {
	if c == nil || c.actorTrail == nil || issue <= 0 {
		return
	}
	c.actorTrail(repo, issue, entry)
}

// consolidatorFromCredits returns the consolidator's qualifier and the
// decomposer's role/actor from a credit list, or empty strings when the item
// was not consolidated.
func consolidatorFromCredits(credits []string) (consolidator, filerRole, filer string) {
	for _, credit := range credits {
		role, who, _ := strings.Cut(strings.TrimSpace(credit), ":")
		switch role {
		case CreditConsolidator:
			if consolidator == "" {
				consolidator = who
			}
		case CreditDecomposer, CreditSpektacular:
			if filerRole == "" {
				filerRole, filer = role, who
			}
		}
	}
	return consolidator, filerRole, filer
}

// recordConsolidationTrail records the consolidate and carried stages on the
// children a consolidation PR names. A body without the consolidator credit
// records nothing, so an ordinary PR leaves the ledger untouched.
func (c *Client) recordConsolidationTrail(repo string, issues []int, body string, prNumber int, at time.Time) {
	if c == nil || prNumber <= 0 || len(issues) == 0 {
		return
	}
	credits := ParseCreditMarker(body)
	consolidator, _, _ := consolidatorFromCredits(credits)
	if !hasCreditRole(credits, CreditConsolidator) {
		return
	}
	actor := strings.TrimSpace(consolidator)
	if actor == "" {
		actor = "bundle"
	}
	children := append([]int(nil), issues...)
	for _, n := range issues {
		c.recordActorTrail(repo, n, claims.TrailEntry{
			Stage: claims.TrailStageConsolidated, Role: claims.TrailRoleConsolidator, Actor: actor,
			At: at, PRRepo: repo, PR: prNumber, Children: children,
		})
		c.recordActorTrail(repo, n, claims.TrailEntry{
			Stage: claims.TrailStageCarried, Role: claims.TrailRoleConsolidator, Actor: actor,
			At: at, PRRepo: repo, PR: prNumber,
		})
	}
}

// hasCreditRole reports whether credits names role.
func hasCreditRole(credits []string, role string) bool {
	for _, credit := range credits {
		if r, _, _ := strings.Cut(credit, ":"); r == role {
			return true
		}
	}
	return false
}
