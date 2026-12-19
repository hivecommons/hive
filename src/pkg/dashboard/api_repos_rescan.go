package dashboard

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"time"
)

// repoRescanDebounce is the server-side floor between two operator-initiated
// repository rescans. The Rescan button in the REPOSITORIES header is a
// one-click GitHub enumeration of every watched repo (issues + PRs + CI
// status), so — exactly like the ACMM Re-evaluate button it is modelled on —
// holding it down must not be able to spend the hive's API budget. A request
// inside the window is answered from the last scan's counts instead of
// re-hitting GitHub.
const repoRescanDebounce = 30 * time.Second

// repoRescanTimeout bounds one enumeration. A hive watching many repos, or a
// GitHub that is rate-limiting, must not leave the button spinning forever.
const repoRescanTimeout = 90 * time.Second

// ReposRescanResult is the body of POST /api/repos/rescan (the 202/200 start,
// join or debounce answer) and of GET /api/repos/rescan (the latest attempt).
// POST never carries a final failed or idle status; those come from GET only.
//
// Status distinguishes the outcomes the caller must render differently:
//
//	rescanned   — GitHub was queried; the counts below are from this scan.
//	debounced   — a scan finished less than repoRescanDebounce ago; the counts
//	              are that scan's, and RetryAfterS says when a new one is
//	              allowed. NOT an error: the data really is that fresh.
//	in-progress — a rescan is running; the counts are the previous scan's.
//	failed      — the latest attempt failed (Error contains the reason).
//	idle        — no scan has been requested yet.
type ReposRescanResult struct {
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
	Issues      int    `json:"issues"`
	PRs         int    `json:"prs"`
	Hold        int    `json:"hold"`
	Repos       int    `json:"repos"`
	ScannedAt   string `json:"scanned_at,omitempty"`
	RetryAfterS int    `json:"retry_after_s,omitempty"`
	// Result is the shared row-action outcome for the dashboard's toast; the
	// rescan is hive-wide, so Target is left for the caller to fill.
	Result *RowActionResult `json:"result,omitempty"`
}

// reposRescanRowResult reads a rescan outcome into the shared row-action
// result. A debounced or in-progress answer is a no-op, not an error.
func reposRescanRowResult(r ReposRescanResult) *RowActionResult {
	switch r.Status {
	case "rescanned":
		return &RowActionResult{Action: rowActionRescanned, Outcome: "Rescanned " + strconv.Itoa(r.Repos) + " repositories: " + strconv.Itoa(r.Issues) + " open issues, " + strconv.Itoa(r.PRs) + " open PRs.",
			Next: "The tracker re-reads every row from this scan; stages move on the next refresh."}
	case "in-progress":
		res := rowActionNoopResult(RowActionTarget{}, "a rescan is running", time.Time{}, "")
		res.Next = "Its results land on the next refresh."
		return &res
	case "debounced":
		at, _ := time.Parse(time.RFC3339, r.ScannedAt)
		res := rowActionNoopResult(RowActionTarget{}, "a rescan finished moments ago", at, "")
		res.Next = "The data is that fresh; another rescan is allowed in " + strconv.Itoa(r.RetryAfterS) + "s."
		return &res
	}
	return nil
}

// handleReposRescan starts (or joins) an on-demand re-enumeration of the
// watched repositories' open issues and pull requests and answers 202 at once;
// the scan runs in a background goroutine and its outcome is read from
// GET /api/repos/rescan. The audit user is captured from the request before
// the goroutine starts, since the request context ends with the response.
// The scan republishes the dashboard status snapshot, so
// the REPOSITORIES cards show the current tickets without waiting out the
// governor's eval interval (up to several minutes in idle/quiet mode).
//
// It runs the READ-ONLY half of the governor's eval cycle — enumeration, CI
// enrichment and the duplicate-PR claim guard — and none of the side effects:
// no mode change, no agent kicks, no advisory posting, no escalation sweep.
// Pressing the button can therefore never start work; it only refreshes what
// the operator is looking at.
//
// Deliberately not owner-gated, matching the ACMM `?refresh=1` precedent it
// mirrors: this is a refresh of read-only data that any dashboard viewer can
// already see, and the far more expensive ACMM re-evaluation is ungated too.
// The API budget is protected by repoRescanDebounce, not by a role.
func (s *Server) handleReposRescan(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.RescanReposFunc == nil {
		jsonError(w, "repository rescan is not available on this hive", http.StatusServiceUnavailable)
		return
	}

	s.repoRescanMu.Lock()
	// A rescan already in flight: answer immediately with the previous scan's
	// counts rather than queueing a second enumeration behind the first. Two
	// operators (or a double-click) must cost one GitHub sweep, not two.
	if s.repoRescanInFlight {
		last := inProgressView(s.repoRescanLast)
		s.repoRescanMu.Unlock()
		jsonStatusResponse(w, http.StatusAccepted, last)
		return
	}
	if !s.repoRescanAt.IsZero() {
		if age := time.Since(s.repoRescanAt); age < repoRescanDebounce {
			last := s.repoRescanLast
			s.repoRescanMu.Unlock()
			last.Status = "debounced"
			last.RetryAfterS = int(math.Ceil((repoRescanDebounce - age).Seconds()))
			last.Result = reposRescanRowResult(last)
			jsonResponse(w, last)
			return
		}
	}
	s.repoRescanInFlight = true
	last := inProgressView(s.repoRescanLast)
	s.repoRescanMu.Unlock()

	go s.runReposRescan(requestUser(r))
	jsonStatusResponse(w, http.StatusAccepted, last)
}

// handleReposRescanStatus reports the latest attempt without starting a scan.
func (s *Server) handleReposRescanStatus(w http.ResponseWriter, r *http.Request) {
	s.repoRescanMu.Lock()
	last := s.repoRescanLast
	if s.repoRescanInFlight {
		last = inProgressView(last)
	} else if last.Status == "" {
		last.Status = "idle"
	}
	s.repoRescanMu.Unlock()
	jsonResponse(w, last)
}

func (s *Server) runReposRescan(user string) {
	// This runs in a bare goroutine: a panic (a nil dep, a bad enumeration
	// payload) would take down the whole dashboard and leave repoRescanInFlight
	// stuck true, so every later rescan would answer "in-progress" forever.
	// Recover, record the attempt as failed and always release the flag.
	defer func() {
		if rec := recover(); rec != nil {
			if s.logger != nil {
				s.logger.Error("manual repository rescan panicked", "panic", rec)
			}
			s.finishReposRescanFailed("repository rescan failed unexpectedly")
		}
	}()

	// Bounded, and deliberately NOT derived from the request's context: a browser tab
	// closed mid-scan would otherwise cancel the enumeration after the API
	// calls had already been spent, leaving the cards stale and the budget
	// gone. The scan finishes and publishes; only the response is lost.
	base := context.Background()
	if s.deps.Ctx != nil {
		base = s.deps.Ctx
	}
	ctx, cancel := context.WithTimeout(base, repoRescanTimeout)
	defer cancel()

	actionable, err := s.deps.RescanReposFunc(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("manual repository rescan failed", "error", err)
		}
		s.finishReposRescanFailed(err.Error())
		return
	}

	result := ReposRescanResult{Status: "rescanned", ScannedAt: time.Now().UTC().Format(time.RFC3339)}
	if actionable != nil {
		result.Issues = actionable.Issues.Count
		result.PRs = actionable.PRs.Count
		result.Hold = actionable.Hold.Total
		result.Repos = len(actionable.TotalByRepo)
	}
	if result.Repos == 0 && s.deps.Config != nil {
		result.Repos = len(s.deps.Config.Project.Repos)
	}

	result.Result = reposRescanRowResult(result)
	s.AuditLog(user, "repos_rescan", auditDetail(
		"issues", strconv.Itoa(result.Issues),
		"prs", strconv.Itoa(result.PRs),
		"repos", strconv.Itoa(result.Repos),
	), "")

	s.repoRescanMu.Lock()
	s.repoRescanAt = time.Now()
	s.repoRescanLast = result
	s.repoRescanInFlight = false
	s.repoRescanMu.Unlock()
}

// inProgressView returns the previous scan's counts presented as the running
// scan's answer. It copies, so the stored attempt is never mutated.
func inProgressView(last ReposRescanResult) ReposRescanResult {
	last.Status = "in-progress"
	last.Error = ""
	last.RetryAfterS = 0
	last.Result = reposRescanRowResult(last)
	return last
}

// finishReposRescanFailed records the latest attempt as failed and releases
// the in-flight flag. Every failure path goes through it so the stored state
// and the lock discipline cannot drift between copies.
func (s *Server) finishReposRescanFailed(msg string) {
	s.repoRescanMu.Lock()
	defer s.repoRescanMu.Unlock()
	// Only the failure is reported: the previous scan's counts and timestamp
	// must not read as this attempt's result. (A later in-progress or debounce
	// answer therefore starts from zero counts until a scan succeeds.)
	s.repoRescanLast = ReposRescanResult{Status: "failed", Error: msg}
	s.repoRescanInFlight = false
}
