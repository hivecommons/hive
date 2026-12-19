package github

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// Claim-derived state is DERIVED, not sticky (hivecommons/hive#24141).
//
// `hive/claimed-by-human` is written when a claim begins and, before this
// reconciler, nothing took it off when the claim ended unless the release hook
// ran and its write landed. A claim that ended any other way — a hand removal
// that was itself refused, a ledger reset, a release whose label write failed —
// left the label behind, and every reader that honours it (the Ready-work
// queue's issueHolds, the claims API) withheld the issue from contributors for
// days with no claim anywhere behind it (#24141, #24407).
//
// The live claim ledger is the authority. When it is installed and holds no
// claim on the issue, and the forge carries no live marker claim either, the
// label is debris from a claim that ended and comes off in this cycle. The
// removal is idempotent (a second pass finds no label), never touches an issue
// the ledger holds a claim on, and never touches one whose holder is still
// renewing a marker claim.

// staleClaimLabelReportMax bounds the once-per-issue report. Past it the
// ledger is dropped wholesale, like the hive's other bounded caches: a
// re-report after the drop costs one log line.
const staleClaimLabelReportMax = 4096

// staleClaimLabelReports is the once-per-issue audit ledger for
// reconcileStaleHumanClaimLabel, so a label that is still there because the
// removal failed logs once, not on every enumeration cycle.
var staleClaimLabelReports = struct {
	mu       sync.Mutex
	reported map[string]bool
}{}

// resetStaleClaimLabelReports clears the once-per-issue ledger; tests call it
// so each case starts from "never reported".
func resetStaleClaimLabelReports() {
	staleClaimLabelReports.mu.Lock()
	defer staleClaimLabelReports.mu.Unlock()
	staleClaimLabelReports.reported = nil
}

func reportStaleClaimLabel(logger *slog.Logger, repo string, number int) {
	key := strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
	staleClaimLabelReports.mu.Lock()
	if staleClaimLabelReports.reported == nil || len(staleClaimLabelReports.reported) >= staleClaimLabelReportMax {
		staleClaimLabelReports.reported = map[string]bool{}
	}
	first := !staleClaimLabelReports.reported[key]
	staleClaimLabelReports.reported[key] = true
	staleClaimLabelReports.mu.Unlock()
	if !first || logger == nil {
		return
	}
	logger.Info("claimed-by label: the live claim ledger holds no claim on this issue; removing the stale claim label",
		"repo", repo, "issue", number, "label", claims.ClaimedByHumanLabel)
}

// reconcileStaleHumanClaimLabel removes `hive/claimed-by-human` from an issue
// the live claim ledger does not hold. It returns whether it removed the
// label.
//
// It acts only with a ledger installed: without one, "no live claim" cannot be
// told from "not recorded", and the label is the only claim signal there is
// (claims-off hives behave exactly as before). It keeps the label while the
// forge carries a live marker claim, so a holder who is actively renewing a
// claim never loses it, and a marker read failure fails closed. An assignee is
// not evidence here: an assignment the ledger does not back is an orphan the
// claim reader already ignores (orphanAssigneeClaim), and it must not keep a
// claim label alive.
func (c *Client) reconcileStaleHumanClaimLabel(ctx context.Context, in IssueStageInput, now time.Time, logger *slog.Logger) bool {
	if c == nil || in.Number <= 0 || !issueHasLabel(in.Labels, claims.ClaimedByHumanLabel) {
		return false
	}
	live, installed := c.HasLiveIssueClaim(in.Repo, in.Number, now)
	if !installed || live {
		return false
	}
	// Claims switched off at runtime leave the ledger installed (a reload only
	// re-policies it), but the hand-applied label is then the only claim signal
	// again: leave it alone, as on a hive booted with claims off.
	enabled, ttl := c.issueClaimsSetting()
	if !enabled {
		return false
	}
	// A live marker claim is an explicit statement by a trusted writer and
	// outranks the ledger's silence (the ledger's own write can have failed).
	owner, repo := c.splitRepo(in.Repo)
	issue := Issue{Repo: in.Repo, Number: in.Number, UpdatedAt: in.UpdatedAt, Assignees: in.Assignees}
	if _, markerLive, err := c.issueClaimFor(ctx, owner, repo, &issue, ttl, now); err != nil || markerLive {
		if err != nil && logger != nil {
			logger.Warn("claimed-by label: claim read failed; keeping the label this cycle",
				"repo", in.Repo, "issue", in.Number, "error", err)
		}
		return false
	}
	if err := c.RemoveLabelsFresh(ctx, in.Repo, in.Number, claims.ClaimedByHumanLabel); err != nil { // writeback:gated - uses the stage labeler
		if logger != nil {
			logger.Warn("claimed-by label: removing the stale claim label failed", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		return false
	}
	reportStaleClaimLabel(logger, in.Repo, in.Number)
	return true
}
