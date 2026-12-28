package dashboard

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

func (h *ContributeWSHub) configuredAlreadyDoneLabel() string {
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		return h.server.deps.Config.HubView().ContributeAlreadyDoneLabelOrDefault()
	}
	return config.HubConfig{}.ContributeAlreadyDoneLabelOrDefault()
}

func (h *ContributeWSHub) verifyIssueCheckRun(ctx context.Context, repo string, number int, since time.Time) (ghpkg.IssueCheckRunOutcome, error) {
	if h != nil && h.issueCheckRunVerifier != nil {
		return h.issueCheckRunVerifier(ctx, repo, number, since)
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.IssueCheckRunOutcome{State: ghpkg.IssueCheckRunNone}, ghpkg.ErrNoGitHubClient
	}
	return h.server.deps.GHClient.VerifyIssueCheckRun(ctx, repo, number, since)
}

// verdictHeldForIssueCheckRun enforces hivecommons/hive#23245 before a merged
// no_work_needed verdict records a claim, applies hive/already-done, or closes
// the issue:
//
//   - If a later run of the issue body's referenced check workflow after the
//     cited fix merged STILL FAILED, the failure reproduces: reject the
//     settlement, drop hive/already-done and comment why, and clear any
//     no_work_needed offer hold so the issue never lands in Yours to close.
//   - If the verdict reason (or the issue body) says the issue closes on the
//     next green run and no post-merge green run has been observed yet, do not
//     become verified_done: strip any relay-applied hive/already-done label and
//     hold the verdict as awaiting the next run (waiting-on-item, not to-close)
//     until a later run passes or fails.
func (h *ContributeWSHub) verdictHeldForIssueCheckRun(
	ctx context.Context,
	repo string,
	number int,
	reason string,
	claim ghpkg.IssueClaim,
	reporter string,
	dispatchedAt time.Time,
	alreadyDone bool,
) (held bool, disposition string) {
	if h == nil {
		return false, ""
	}
	awaitsNextRun := ghpkg.AwaitsNextGreenRun(reason)
	checkSince := claim.MergedAt
	if checkSince.IsZero() {
		checkSince = dispatchedAt
	}
	outcome, err := h.verifyIssueCheckRun(ctx, repo, number, checkSince)
	if err != nil && !errors.Is(err, ghpkg.ErrNoGitHubClient) {
		if h.logger != nil {
			h.logger.Warn("[contribute-ws] verdict settle: issue check run lookup failed",
				"repo", repo, "number", number, "error", err.Error())
		}
		outcome.State = ghpkg.IssueCheckRunUnknown
	}
	if outcome.State == ghpkg.IssueCheckRunFailed {
		if h.logger != nil {
			h.logger.Info("[contribute-ws] verdict settle: later run of issue check still failed; rejecting already-done claim",
				"repo", repo, "number", number, "pr", claim.PRNumber,
				"run", outcome.LatestURL, "conclusion", outcome.Conclusion)
		}
		h.clearNoWorkVerdict(repo, number)
		h.dropUnverifiedAlreadyDoneCleanup(repo, number)
		if h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
			if _, derr := h.server.deps.GHClient.DropAlreadyDoneForFailingCheck(ctx, repo, number, h.configuredAlreadyDoneLabel(), outcome); derr != nil && !errors.Is(derr, ghpkg.ErrNoGitHubClient) && h.logger != nil {
				h.logger.Warn("[contribute-ws] verdict settle: dropping already-done after failing check run failed",
					"repo", repo, "number", number, "run", outcome.LatestURL, "error", derr.Error())
			}
		}
		return true, verdictDispositionAlreadyDoneCheckFailed
	}
	if (awaitsNextRun || outcome.BodySelfCloses) && outcome.State != ghpkg.IssueCheckRunGreen {
		if h.logger != nil {
			h.logger.Info("[contribute-ws] verdict settle: waiting for next green run before marking done",
				"repo", repo, "number", number, "pr", claim.PRNumber, "check_state", outcome.State)
		}
		if _, rerr := h.removeUnverifiedAlreadyDoneLabel(ctx, repo, number, dispatchedAt); rerr != nil {
			if h.unverifiedAlreadyDoneRetryable(repo, number, unverifiedAlreadyDonePartLabel, 0, rerr) {
				h.queueUnverifiedAlreadyDoneCleanup(unverifiedAlreadyDoneCleanup{
					Repo:         repo,
					Number:       number,
					DispatchedAt: dispatchedAt,
					Reporter:     reporter,
					Label:        true,
				})
			}
		}
		h.markNoWorkAwaitsNextRun(repo, number, reporter, reason, claim, checkSince)
		if alreadyDone {
			return true, verdictDispositionAlreadyDoneAwaitingRun
		}
		return true, ""
	}
	return false, ""
}

// markNoWorkAwaitsNextRun records or updates the issue's no_work_needed hold
// as waiting for the next green run rather than already resolved, so the
// dashboard places it in waiting-on-item instead of Yours to close.
func (h *ContributeWSHub) markNoWorkAwaitsNextRun(repo string, number int, reporter, reason string, claim ghpkg.IssueClaim, mergedAt time.Time) {
	if h == nil || repo == "" || number <= 0 {
		return
	}
	key := worksource.Ref{Repo: repo, Number: number}.Key()
	cooldown := h.configuredWithPRCooldown()
	rec := noWorkVerdictRecord{
		RecordedAt:    time.Now(),
		SuppressHours: cooldown.Hours(),
		Reporter:      reporter,
		Reason:        truncateReasonBytes(reason),
		ReasonKind:    verdictReasonKindAlreadyDone,
		EvidencePR:    claim.PRNumber,
		AwaitsNextRun: true,
		CitedMergedAt: mergedAt,
	}
	h.completedMu.Lock()
	if h.noWorkVerdicts == nil {
		h.noWorkVerdicts = make(map[string]noWorkVerdictRecord)
	}
	h.noWorkVerdicts[key] = rec
	h.completedMu.Unlock()
	h.saveNoWorkVerdicts()
}

func parseNoWorkIssueKey(key string) (repo string, number int, ok bool) {
	idx := strings.LastIndex(key, "#")
	if idx <= 0 || idx+1 >= len(key) {
		return "", 0, false
	}
	n, err := strconv.Atoi(key[idx+1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	repo = strings.TrimSpace(key[:idx])
	if !strings.Contains(repo, "/") {
		return "", 0, false
	}
	return repo, n, true
}

// sweepAwaitingNextRunVerdicts re-checks no_work_needed holds that are waiting
// for a green workflow run (hivecommons/hive#23245). If a later run of the
// issue's check still fails, the wait is cleared (and any already-done label
// is dropped with a note) so the issue returns to live work. If a later run is
// observed green, AwaitsNextRun is lifted so an open issue that failed to
// self-close can proceed to close.
func (h *ContributeWSHub) sweepAwaitingNextRunVerdicts(ctx context.Context, now time.Time) int {
	if h == nil {
		return 0
	}
	if h.issueCheckRunVerifier == nil && (h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil) {
		return 0
	}
	type candidate struct {
		key string
		rec noWorkVerdictRecord
	}
	h.completedMu.Lock()
	var pending []candidate
	for key, rec := range h.noWorkVerdicts {
		if !rec.AwaitsNextRun || now.Sub(rec.RecordedAt) >= rec.suppressWindow() {
			continue
		}
		pending = append(pending, candidate{key: key, rec: rec})
	}
	h.completedMu.Unlock()
	if len(pending) == 0 {
		return 0
	}
	resolved := 0
	for i, c := range pending {
		if i >= unverifiedAlreadyDoneCleanupMaxPerPass || ctx.Err() != nil {
			break
		}
		repo, number, ok := parseNoWorkIssueKey(c.key)
		if !ok {
			continue
		}
		since := c.rec.CitedMergedAt
		if since.IsZero() {
			since = c.rec.RecordedAt
		}
		outcome, err := h.verifyIssueCheckRun(ctx, repo, number, since)
		if err != nil {
			continue
		}
		switch outcome.State {
		case ghpkg.IssueCheckRunFailed:
			if h.logger != nil {
				h.logger.Info("[contribute-ws] awaiting-next-run verdict cleared: a later run of the issue check still failed",
					"repo", repo, "number", number, "run", outcome.LatestURL, "conclusion", outcome.Conclusion)
			}
			h.clearNoWorkVerdict(repo, number)
			if h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
				if _, derr := h.server.deps.GHClient.DropAlreadyDoneForFailingCheck(ctx, repo, number, h.configuredAlreadyDoneLabel(), outcome); derr != nil && !errors.Is(derr, ghpkg.ErrNoGitHubClient) && h.logger != nil {
					h.logger.Warn("[contribute-ws] awaiting-next-run: dropping already-done label failed",
						"repo", repo, "number", number, "run", outcome.LatestURL, "error", derr.Error())
				}
			}
			resolved++
		case ghpkg.IssueCheckRunGreen:
			updated := false
			h.completedMu.Lock()
			if cur, exists := h.noWorkVerdicts[c.key]; exists && cur.RecordedAt.Equal(c.rec.RecordedAt) {
				cur.AwaitsNextRun = false
				h.noWorkVerdicts[c.key] = cur
				updated = true
			}
			h.completedMu.Unlock()
			if updated {
				resolved++
				h.saveNoWorkVerdicts()
				if h.logger != nil {
					h.logger.Info("[contribute-ws] awaiting-next-run verdict confirmed green",
						"repo", repo, "number", number, "run", outcome.LatestURL)
				}
			}
		}
	}
	return resolved
}
