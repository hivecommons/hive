package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// "Let hive decide" (Decide… › Let hive decide) on an activity-monitor row
// parked on a person. Where the sibling verbs in api_repo_item_decision.go
// record what the operator chose, this one has the hive choose as the
// owner's delegate under delegatedecision.PolicyText and records the result
// exactly as a human decision would be recorded — the `/hive decision <text>`
// comment, the parking labels lifted (Client.RecordOperatorIssueDecision) or
// the queue approval on the PR head — stamped with delegatedecision.Marker so
// the audit log can count delegated decisions apart from human ones.
//
// POST …/items/{number}/decide-delegated starts a job and answers 202 with
// its id; GET the same path reads the job. The job gathers the item from
// GitHub, runs delegatedecision.Run (policy + rails) — or, when
// decisions.delegate.llm.enabled is on and the rules fall through to the
// reversible default, the owner-delegate decider turn
// (api_repo_item_decide_delegated_llm.go) — and executes the allowed actions
// through the existing GitHub helpers. Nothing here merges, lifts a
// hold or clears the sentinel label; the auto-merge engine, a person and the
// sentinel sweep respectively own those.
//
// Authorisation is the repo-hold bar (canToggleRepoHold) plus a signed-in
// user, like the sibling decision endpoint; the setting
// decisions.delegate.enabled (default on) and the per-repository override
// decisions.delegate.repos.<key>.enabled gate it.
const (
	auditRepoItemDecisionDelegated = "repo_item_decision_delegated"

	delegatedDecisionMaxBody = 16 << 10

	delegatedDecisionJobTTL      = 30 * time.Minute
	delegatedDecisionGatherLimit = 100

	delegatedJobStatusRunning = "running"
	delegatedJobStatusDone    = "done"
	delegatedJobStatusFailed  = "failed"
	delegatedJobStatusStuck   = "stuck"

	delegatedLabelColorNeedsOwner = "b60205"
	delegatedLabelColorFlaky      = "fbca04"
	delegatedLabelColorTriage     = "0e8a16"
)

// delegatedDecisionRunAsync runs jobs on a goroutine; tests set it false to
// execute inline.
var delegatedDecisionRunAsync = true

type delegatedDecisionRequest struct {
	// Type is "issue" or "pr"; unknown reads as issue.
	Type string `json:"type"`
	// Reason / Caption / SentinelReason are the tracker row's own words for
	// the park, so the decider sees what the operator saw.
	Reason         string `json:"reason"`
	Caption        string `json:"caption"`
	SentinelReason string `json:"sentinel_reason"`
	// PRs, on an issue, names the open pull requests nested under it as the
	// tracker row showed them. Two or more make the job decide each PR on
	// its own and report every outcome (delegatedDecisionItem) instead of
	// deciding the issue — an issue row with several PRs never silently
	// picks one (hivecommons/hive#15009). Empty: the dashboard's own
	// snapshot is consulted the same way.
	PRs []int `json:"prs,omitempty"`
	// Force re-runs the decision past the "already recorded" dedup (the
	// `decide:delegate:rerun` option on a stuck decision).
	Force bool `json:"force,omitempty"`
	// Chosen names the preview button that sent this request
	// (hivecommons/hive#15126); the ledger records it as the action's note.
	Chosen string `json:"chosen,omitempty"`
	// Head is the PR head the tracker row showed; it only keys the
	// preview's plan cache, so a push asks GitHub afresh.
	Head string `json:"head,omitempty"`
	// NoMerge decides without the merger role, so an approval is the
	// `/lgtm` + `/approve` path and never an Approve review queued for
	// auto-merge. Admin MCP always sends it (repository.item_delegate):
	// queueing a merge is excluded there. It can only narrow what the
	// caller's role allows.
	NoMerge bool `json:"no_merge,omitempty"`
}

// delegatedDecisionJob is the wire shape of one job.
type delegatedDecisionJob struct {
	ID                 string                     `json:"id"`
	Repo               string                     `json:"repo"`
	Number             int                        `json:"number"`
	Type               string                     `json:"type"`
	Status             string                     `json:"status"`
	Requester          string                     `json:"requester"`
	StartedAt          time.Time                  `json:"started_at"`
	EndedAt            *time.Time                 `json:"ended_at,omitempty"`
	Decision           *delegatedecision.Decision `json:"decision,omitempty"`
	Notes              []string                   `json:"notes,omitempty"`
	Error              string                     `json:"error,omitempty"`
	Marker             string                     `json:"marker,omitempty"`
	ApprovalRecordedAt *time.Time                 `json:"approval_recorded_at,omitempty"`
	ApprovalHeadSHA    string                     `json:"approval_head_sha,omitempty"`
	// Result is the shared row-action outcome (what was decided, on which
	// item, what happens next), added for the dashboard's result toast.
	Result *RowActionResult `json:"result,omitempty"`
	// Items is set when an issue job decided each of its nested PRs
	// separately: one entry per PR, in number order, each with its own
	// decision, notes and result. Result then summarises them
	// (rowActionDecidedEach) and Decision is unset.
	Items []delegatedDecisionItem `json:"items,omitempty"`
	// FromLedger marks a job read back from the operator-action ledger
	// because this process no longer holds it (evicted after
	// delegatedDecisionJobTTL, or started by a process that has since
	// ended): status, requester, start, verdict and rule are what the
	// ledger kept, and the outcome's words are in Notes or Error.
	FromLedger bool `json:"from_ledger,omitempty"`
}

// delegatedDecisionItem is one nested PR's outcome inside an issue job.
type delegatedDecisionItem struct {
	Number   int                        `json:"number"`
	Type     string                     `json:"type"`
	Status   string                     `json:"status"`
	Decision *delegatedecision.Decision `json:"decision,omitempty"`
	Notes    []string                   `json:"notes,omitempty"`
	Error    string                     `json:"error,omitempty"`
	Result   *RowActionResult           `json:"result,omitempty"`
}

// delegatedOutcome is what deciding one item produced, before it is
// written into a job or an item.
type delegatedOutcome struct {
	Decision *delegatedecision.Decision
	Notes    []string
	Result   *RowActionResult
	Err      error
}

type delegatedDecisionJobs struct {
	mu   sync.Mutex
	jobs map[string]*delegatedDecisionJob
	// plans is the preview's short-lived plan cache
	// (api_repo_item_decide_delegated_plan.go).
	plans delegatedPlanCache
	// actors is the preview's "who has been on this" projection cache
	// (delegated_actors.go), shorter-lived than plans.
	actors delegatedActorsCache
}

func delegatedJobKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

func (j *delegatedDecisionJobs) get(key string) (delegatedDecisionJob, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, ok := j.jobs[key]
	if !ok {
		return delegatedDecisionJob{}, false
	}
	return *job, true
}

// start registers a job unless one is already running for the key.
func (j *delegatedDecisionJobs) start(key string, job *delegatedDecisionJob, now time.Time) (delegatedDecisionJob, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.jobs == nil {
		j.jobs = make(map[string]*delegatedDecisionJob)
	}
	for k, old := range j.jobs {
		if old.EndedAt != nil && now.Sub(*old.EndedAt) > delegatedDecisionJobTTL {
			delete(j.jobs, k)
		}
	}
	if old, ok := j.jobs[key]; ok && old.Status == delegatedJobStatusRunning {
		return *old, false
	}
	j.jobs[key] = job
	return *job, true
}

func (j *delegatedDecisionJobs) finish(key string, fn func(*delegatedDecisionJob)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if job, ok := j.jobs[key]; ok {
		fn(job)
		now := time.Now()
		job.EndedAt = &now
	}
}

func (s *Server) delegateDecisionEnabled(repoFull string) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DelegateDecisionConfig{}.IsEnabledFor(repoFull)
	}
	return s.deps.Config.Decisions.Delegate.IsEnabledFor(repoFull)
}

func (s *Server) delegateHiveID() string {
	if s != nil && s.deps != nil && s.deps.Config != nil && strings.TrimSpace(s.deps.Config.HiveID) != "" {
		return strings.TrimSpace(s.deps.Config.HiveID)
	}
	return "hive"
}

// stageAdoptionEnabled mirrors the adoption engine's policy gate
// (governor.labels.stage + .adoption); unreadable config counts as on so
// the request is not refused on a dashboard that cannot see the policy.
func (s *Server) stageAdoptionEnabled() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return true
	}
	stage := s.deps.Config.Governor.Labels.Stage
	return stage.IsEnabled() && stage.Adoption.IsEnabled()
}

func (s *Server) handleRepoItemDecideDelegatedStatus(w http.ResponseWriter, r *http.Request) {
	owner, repoName, number, ok := s.parseRepoItemPath(w, r)
	if !ok {
		return
	}
	job, found := s.delegatedJobs.get(delegatedJobKey(owner+"/"+repoName, number))
	if !found {
		job, found = s.delegatedJobFromLedger(owner+"/"+repoName, number)
	}
	if !found {
		jsonError(w, "no delegated decision for this item", http.StatusNotFound)
		return
	}
	jsonResponse(w, job)
}

// delegatedRestartInterruptedDetail is the outcome a let-hive-decide gets
// when the process running it ended first. Nothing resumes it: the job
// acted with its requester's authority on the head it read, and after a
// restart neither is known to still hold.
const delegatedRestartInterruptedDetail = "interrupted by a hive restart before it finished, and not resumed; part of it may already be on GitHub, so check the item, then ask again"

// settleDelegatedInterruptedByRestart marks every let-hive-decide still
// pending in the ledger as failed (delegatedRestartInterruptedDetail),
// with a log line and an audit entry per item. operatorActions calls it
// once, before this process records anything, so only records a previous
// process left behind are touched. It never re-runs a decision.
func (s *Server) settleDelegatedInterruptedByRestart(st *operatorActionStore) {
	interrupted, err := st.InterruptPendingAfterRestart(operatorActionLetHiveDecide, delegatedRestartInterruptedDetail)
	if err != nil && s.logger != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	for _, it := range interrupted {
		if s.logger != nil {
			s.logger.Warn("delegated decision interrupted by a restart: marked failed, not resumed",
				"repo", it.Repo, "number", it.Number, "job", it.Record.JobID, "requester", it.Record.Actor, "started_at", it.Record.At)
		}
		if s.audit != nil {
			s.audit.LogRecord(it.Record.Actor, auditRepoItemDecisionDelegated+"_failed", auditDetail("repo", it.Repo, "number", strconv.Itoa(it.Number),
				"job", it.Record.JobID, "error", "interrupted by restart; not resumed"), "", it.Repo, it.Number)
		}
		// Off this goroutine: the caller holds the ledger's once.
		go s.reportDelegatedNotLanded(context.Background(), it.Repo, it.Number, it.Record.Actor, delegatedOutcome{Err: errors.New(delegatedRestartInterruptedDetail)})
	}
}

// delegatedJobFromLedger answers the status of an item's latest
// let-hive-decide from the operator-action ledger, for when the job is no
// longer in memory. The newest record that names its job wins; a record
// from before job ids were kept is used only when none does.
func (s *Server) delegatedJobFromLedger(repoFull string, number int) (delegatedDecisionJob, bool) {
	actions := s.operatorActions().List(repoFull, number)
	pick := -1
	for i := len(actions) - 1; i >= 0; i-- {
		if actions[i].Action != operatorActionLetHiveDecide {
			continue
		}
		if actions[i].JobID != "" {
			pick = i
			break
		}
		if pick < 0 {
			pick = i
		}
	}
	if pick < 0 {
		return delegatedDecisionJob{}, false
	}
	a := actions[pick]
	job := delegatedDecisionJob{
		ID: a.JobID, Repo: repoFull, Number: number, Requester: a.Actor, StartedAt: a.At,
		Marker: delegatedecision.Marker(s.delegateHiveID()), FromLedger: true,
	}
	switch a.Outcome {
	case operatorActionOutcomePending:
		job.Status = delegatedJobStatusRunning
	case operatorActionOutcomeFailed:
		job.Status = delegatedJobStatusFailed
		job.Error = a.Detail
	case operatorActionOutcomeNoEffect, operatorActionOutcomeBlocked:
		job.Status = delegatedJobStatusStuck
		if a.Detail != "" {
			job.Notes = []string{a.Detail}
		}
	default:
		job.Status = delegatedJobStatusDone
		if a.Detail != "" {
			job.Notes = []string{a.Detail}
		}
	}
	if a.Verdict != "" {
		// The ledger keeps only verdict, rule and detail. settledDelegatedOutcome
		// appends " — kept for the owner" exactly when the decision kept the park,
		// so that suffix is the record of KeepsPark. The decision's own words were
		// posted on the item as the hive's delegated-decision comment.
		keeps := strings.HasSuffix(a.Detail, " — kept for the owner") || delegatedecision.IsCannotDecide(a.Rule)
		job.Decision = &delegatedecision.Decision{Verdict: delegatedecision.Verdict(a.Verdict), Rule: a.Rule, KeepsPark: keeps}
		job.Notes = append(job.Notes, "read back from the ledger: only the verdict and rule are kept here; the full recommendation is the hive's delegated-decision comment on the item")
	}
	return job, true
}

func (s *Server) handleRepoItemDecideDelegated(w http.ResponseWriter, r *http.Request) {
	owner, repoName, number, ok := s.parseRepoItemPath(w, r)
	if !ok {
		return
	}
	repoFull := owner + "/" + repoName
	if !s.delegateDecisionEnabled(repoFull) {
		jsonError(w, "delegated decisions are disabled (decisions.delegate.enabled, or decisions.delegate.repos.<repo>.enabled for this repository)", http.StatusForbidden)
		return
	}
	allowed, status, msg := s.canToggleRepoHold(r, owner, repoName)
	if !allowed {
		jsonError(w, msg, status)
		return
	}
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	if user == "" {
		jsonError(w, "GitHub user session required to delegate a decision", http.StatusUnauthorized)
		return
	}
	if s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		jsonError(w, "GitHub client not configured", http.StatusServiceUnavailable)
		return
	}
	var body delegatedDecisionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, delegatedDecisionMaxBody)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		jsonError(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	itemType := strings.ToLower(strings.TrimSpace(body.Type))
	if itemType != "pr" {
		itemType = "issue"
	}
	// The same answer the row and the preview read (hivecommons/hive#27736):
	// nothing is decided for an item the one rule does not ask about.
	if why, refused := s.delegatedDecideRefusal(repoFull, number, itemType); refused {
		jsonError(w, why, http.StatusConflict)
		return
	}
	now := time.Now()
	key := delegatedJobKey(repoFull, number)
	job := &delegatedDecisionJob{
		ID: key + "@" + strconv.FormatInt(now.UnixNano(), 36), Repo: repoFull, Number: number, Type: itemType,
		Status: delegatedJobStatusRunning, Requester: user, StartedAt: now, Marker: delegatedecision.Marker(s.delegateHiveID()),
	}
	snapshot, started := s.delegatedJobs.start(key, job, now)
	if started {
		// The decision is being recorded: a cached preview would hide it.
		s.delegatedJobs.plans.forget(repoFull, number)
		s.delegatedJobs.actors.forget(repoFull, number)
	}
	if !started {
		w.WriteHeader(http.StatusConflict)
		jsonResponse(w, snapshot)
		return
	}
	mergerRole := !body.NoMerge && config.RoleAtLeast(r.Header.Get("X-Hive-Role"), config.RoleMerger) &&
		(!isOwnerRole(r.Header.Get("X-Hive-Role")) || r.Header.Get(ownerRoleVerifiedHeader) == "true")
	run := func() {
		ctx := context.Background()
		if s.deps.Ctx != nil {
			ctx = s.deps.Ctx
		}
		s.runDelegatedDecision(ctx, key, repoFull, number, itemType, user, mergerRole, body)
	}
	if delegatedDecisionRunAsync {
		// The response wrapper records the pending action after this handler
		// returns. Starting sooner lets a fast job settle a nonexistent row.
		start := func() { go run() }
		if recorder, ok := w.(*operatorActionWriter); ok {
			recorder.afterRecord = start
		} else {
			start()
		}
		w.WriteHeader(http.StatusAccepted)
		jsonResponse(w, snapshot)
		return
	}
	run()
	done, _ := s.delegatedJobs.get(key)
	jsonResponse(w, done)
}

// runDelegatedDecision gathers, decides, executes and records one job. An
// issue with two or more open nested PRs is decided per PR (see
// delegatedDecisionRequest.PRs); anything else is decided as one item.
func (s *Server) runDelegatedDecision(ctx context.Context, key, repoFull string, number int, itemType, user string, mergerRole bool, req delegatedDecisionRequest) {
	if s.logger != nil {
		jobID := ""
		if job, ok := s.delegatedJobs.get(key); ok {
			jobID = job.ID
		}
		s.logger.Info("delegated decision started", "repo", repoFull, "number", number, "type", itemType, "requester", user, "job", jobID)
	}
	if itemType == "issue" {
		if prs := s.delegatedNestedOpenPRs(repoFull, number, req.PRs); len(prs) >= delegatedFanOutMinPRs {
			s.runDelegatedDecisionPerPR(ctx, key, repoFull, number, prs, user, mergerRole, req)
			return
		}
	}
	out := s.decideDelegatedOne(ctx, repoFull, number, itemType, user, mergerRole, req)
	s.delegatedJobs.finish(key, func(j *delegatedDecisionJob) {
		j.Decision = out.Decision
		j.Notes = out.Notes
		j.Result = out.Result
		if out.Err != nil {
			j.Status = delegatedJobStatusFailed
			j.Error = out.Err.Error()
			return
		}
		if out.Result != nil && out.Result.Action == rowActionNoEffect {
			// Mid-flight deferrals are not "stuck" — they are expected to resolve
			// when CI/review finishes.
			if out.Result.Rule == delegatedecision.RuleMidFlight {
				j.Status = delegatedJobStatusDone
			} else if out.Decision != nil && delegatedDecisionResolves(out.Decision.Verdict) {
				// The verdict was meant to resolve the park (approve, direction,
				// adopt, close) but the effect hasn't happened: this is stuck.
				j.Status = delegatedJobStatusStuck
			} else {
				// Verdicts that intentionally keep the park (recommend-only,
				// refused, operator-action) are not stuck.
				j.Status = delegatedJobStatusDone
			}
		} else {
			j.Status = delegatedJobStatusDone
		}
	})
	s.settleDelegatedJob(key, repoFull, number)
	s.reportDelegatedNotLanded(ctx, repoFull, number, user, out)
}

// settleDelegatedJob records the finished job's outcome on the operator-
// action ledger so the row's decision badge can show what hive did next.
func (s *Server) settleDelegatedJob(key, repoFull string, number int) {
	if done, ok := s.delegatedJobs.get(key); ok {
		if s.logger != nil {
			verdict := ""
			if done.Decision != nil {
				verdict = string(done.Decision.Verdict)
			}
			s.logger.Info("delegated decision ended", "repo", repoFull, "number", number, "job", done.ID, "status", done.Status, "verdict", verdict, "error", done.Error)
		}
		s.settleOperatorAction(repoFull, number, &done)
		// Invalidate the status cache so the your-turn aggregate reflects
		// the decision immediately on the next read.
		s.statusMu.Lock()
		s.statusMutationEpoch++
		s.statusMu.Unlock()
	}
}

// delegatedFanOutMinPRs is the number of open nested PRs from which an
// issue's delegated decision is made per PR rather than on the issue.
const delegatedFanOutMinPRs = 2

// runDelegatedDecisionPerPR decides each nested PR on its own — each under
// its own job key too, so a GET on the PR's path reads it and a concurrent
// click on that PR is answered as already running — and writes the per-PR
// outcomes and a summary into the issue's job.
func (s *Server) runDelegatedDecisionPerPR(ctx context.Context, key, repoFull string, number int, prs []int, user string, mergerRole bool, req delegatedDecisionRequest) {
	items := make([]delegatedDecisionItem, 0, len(prs))
	prReq := req
	prReq.PRs = nil
	// The operator confirmed the issue's plan, not each PR's: a nested
	// person-authored PR whose issue a merged PR already fixed still only
	// gets its close recommended, never taken on that confirmation.
	prReq.Chosen = ""
	for _, pr := range prs {
		item := delegatedDecisionItem{Number: pr, Type: "pr", Status: delegatedJobStatusDone}
		prKey := delegatedJobKey(repoFull, pr)
		now := time.Now()
		sub := &delegatedDecisionJob{
			ID: prKey + "@" + strconv.FormatInt(now.UnixNano(), 36), Repo: repoFull, Number: pr, Type: "pr",
			Status: delegatedJobStatusRunning, Requester: user, StartedAt: now, Marker: delegatedecision.Marker(s.delegateHiveID()),
		}
		if _, started := s.delegatedJobs.start(prKey, sub, now); !started {
			item.Status = delegatedJobStatusFailed
			item.Error = "a delegated decision is already running for this pull request"
			items = append(items, item)
			continue
		}
		out := s.decideDelegatedOne(ctx, repoFull, pr, "pr", user, mergerRole, prReq)
		item.Decision, item.Notes, item.Result = out.Decision, out.Notes, out.Result
		if out.Err != nil {
			item.Status = delegatedJobStatusFailed
			item.Error = out.Err.Error()
		} else if out.Result != nil && out.Result.Action == rowActionNoEffect {
			// Mid-flight deferrals are not "stuck" — they are expected to resolve
			// when CI/review finishes.
			if out.Result.Rule == delegatedecision.RuleMidFlight {
				item.Status = delegatedJobStatusDone
			} else if out.Decision != nil && delegatedDecisionResolves(out.Decision.Verdict) {
				// The verdict was meant to resolve the park (approve, direction,
				// adopt, close) but the effect hasn't happened: this is stuck.
				item.Status = delegatedJobStatusStuck
			} else {
				// Verdicts that intentionally keep the park (recommend-only,
				// refused, operator-action) are not stuck.
				item.Status = delegatedJobStatusDone
			}
		} else {
			item.Status = delegatedJobStatusDone
		}
		s.delegatedJobs.finish(prKey, func(j *delegatedDecisionJob) {
			j.Decision, j.Notes, j.Result, j.Status, j.Error = item.Decision, item.Notes, item.Result, item.Status, item.Error
		})
		s.settleDelegatedJob(prKey, repoFull, pr)
		s.reportDelegatedNotLanded(ctx, repoFull, pr, user, out)
		items = append(items, item)
	}
	result := delegatedPerPRResult(repoFull, number, items)
	s.delegatedJobs.finish(key, func(j *delegatedDecisionJob) {
		j.Items = items
		j.Result = &result
		j.Status = delegatedJobStatusDone
		failed := 0
		stuck := 0
		for _, it := range items {
			if it.Error != "" {
				failed++
				if j.Error == "" {
					j.Error = fmt.Sprintf("#%d: %s", it.Number, it.Error)
				}
			}
			if it.Status == delegatedJobStatusStuck {
				stuck++
			}
			j.Notes = append(j.Notes, fmt.Sprintf("#%d: %s", it.Number, delegatedItemWord(it)))
		}
		if failed == len(items) {
			j.Status = delegatedJobStatusFailed
		} else if stuck > 0 {
			j.Status = delegatedJobStatusStuck
		} else {
			j.Error = ""
		}
	})
	s.settleDelegatedJob(key, repoFull, number)
	numbers := make([]string, 0, len(prs))
	for _, pr := range prs {
		numbers = append(numbers, strconv.Itoa(pr))
	}
	s.audit.LogRecord(user, auditRepoItemDecisionDelegated, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", "issue",
		"per_pr", strings.Join(numbers, ","), "policy", delegatedecision.PolicyName), "", repoFull, number)
}

// delegatedNestedOpenPRs is the open PRs nested under an issue: the
// dashboard's hint when it sent one, else the tracker's own pairing from
// the last enumeration (the same linked_prs the row drew). Sorted, deduped,
// never the issue itself.
func (s *Server) delegatedNestedOpenPRs(repoFull string, number int, hint []int) []int {
	if len(hint) == 0 && s != nil {
		s.statusMu.RLock()
		status := s.status
		s.statusMu.RUnlock()
		if status != nil {
			hint = delegatedNestedPRNumbers(s.buildStageTracker(status, s.stageStoreOrShared(), time.Now().UTC()).Items, repoFull, number)
		}
	}
	seen := map[int]bool{}
	out := make([]int, 0, len(hint))
	for _, n := range hint {
		if n <= 0 || n == number || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// delegatedNestedPRNumbers reads an issue's linked_prs out of tracker items.
func delegatedNestedPRNumbers(items []StageTrackerItem, repoFull string, number int) []int {
	for _, it := range items {
		if it.Kind != "issue" || it.Number != number || !strings.EqualFold(it.Repo, repoFull) {
			continue
		}
		out := make([]int, 0, len(it.LinkedPRs))
		for _, lp := range it.LinkedPRs {
			out = append(out, lp.Number)
		}
		return out
	}
	return nil
}

// delegatedItemWord is one PR's outcome in a few words for the summary.
func delegatedItemWord(it delegatedDecisionItem) string {
	switch {
	case it.Error != "":
		return "failed — " + it.Error
	case it.Result != nil && it.Result.Action == rowActionNoop:
		return "no change (already decided)"
	case it.Result != nil && it.Result.Action == rowActionNoEffect && it.Result.Rule == delegatedecision.RuleMidFlight:
		return "skipped (" + strings.TrimSuffix(strings.TrimPrefix(it.Result.Outcome, "Not decided: "), ".") + ")"
	case it.Result != nil:
		word := it.Result.Action
		if it.Result.Rule != "" {
			word += " (" + strings.ReplaceAll(it.Result.Rule, "-", " ") + ")"
		}
		return word
	}
	return "decided"
}

// delegatedPerPRResult summarises the per-PR outcomes for the issue row's
// toast: "#17 approved (small low risk); #20 recommended (sentinel
// untrusted)". Each PR's own result carries its outcome and next step.
func delegatedPerPRResult(repoFull string, number int, items []delegatedDecisionItem) RowActionResult {
	parts := make([]string, 0, len(items))
	decided, noop, failed, waiting := 0, 0, 0, 0
	for _, it := range items {
		parts = append(parts, "#"+strconv.Itoa(it.Number)+" "+delegatedItemWord(it))
		switch {
		case it.Error != "":
			failed++
		case it.Result != nil && it.Result.Action == rowActionNoEffect && it.Result.Rule == delegatedecision.RuleMidFlight:
			waiting++
		case it.Result != nil && it.Result.Action == rowActionNoop:
			noop++
		default:
			decided++
		}
	}
	out := RowActionResult{Action: rowActionDecidedEach, Target: rowActionTarget(repoFull, rowActionTargetIssue, number)}
	out.Outcome = fmt.Sprintf("Decided each of the %d nested pull requests: %s.", len(items), strings.Join(parts, "; "))
	out.Next = fmt.Sprintf("%d sent · %d decided · %d no-op", len(items), decided, noop)
	if waiting > 0 {
		out.Next += fmt.Sprintf(" · %d skipped (CI or review still running)", waiting)
	}
	if failed > 0 {
		out.Next += fmt.Sprintf(" · %d failed", failed)
	}
	out.Next += ". Each PR's own toast says what happens next."
	return out
}

// decideDelegatedOne gathers, decides, executes and audits one item.
func (s *Server) decideDelegatedOne(ctx context.Context, repoFull string, number int, itemType, user string, mergerRole bool, req delegatedDecisionRequest) delegatedOutcome {
	in, err := s.gatherDelegatedInput(ctx, repoFull, number, itemType, req)
	if err != nil {
		s.audit.LogRecord(user, auditRepoItemDecisionDelegated+"_failed", auditDetail("repo", repoFull, "number", strconv.Itoa(number), "error", err.Error()), "", repoFull, number)
		return delegatedOutcome{Err: err}
	}
	// A head whose CI is still running or whose review is unfinished is not
	// decided on (hivecommons/hive#18889): an approval here would be an
	// approval of a head nobody has finished checking. Force does not lift
	// it — "re-run" repeats a decision, it does not make a head ready.
	if mf := s.delegatedMidFlight(repoFull, number, in); mf != nil {
		return s.delegatedMidFlightOutcome(repoFull, number, itemType, user, mf)
	}
	// Only a CI re-run is missing: ask for it again, and decide nothing.
	if out, ok := s.delegatedRerunOutcome(ctx, in, user); ok {
		return out
	}
	// Consult the applied native decision BEFORE invoking any paid decider.
	// A posted AI verdict alone is not proof of durable application.
	if in.Kind == delegatedecision.KindPR && !req.Force {
		if approval, ok := repoItemDecisionChangeRequests().For(repoFull, number, in.HeadSHA); ok &&
			approval.IsApproval() && approval.Actor == user && approval.BodyDigest != "" &&
			approval.BodyDigest == review.PullRequestBodyDigest(in.Title, in.Body) {
			d := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: "recorded-approval", Text: "approve"}
			result := rowActionNoopResult(rowActionTarget(repoFull, rowActionTargetPR, number), "native approval already recorded for this head", approval.RecordedAt, "")
			result.Next = "Approval is recorded, not merge readiness: current review, CI, hold, sentinel and queue requirements still apply."
			return delegatedOutcome{Decision: &d, Notes: []string{"native approval already applied; no paid re-decision or reporting replay"}, Result: &result}
		}
	}
	// An early-stage issue nobody is moving: moved forward, or one sentence
	// on what the owner must do (api_repo_item_decide_next_step.go).
	if out, ok := s.nextStepOutcome(ctx, in, user); ok {
		return out
	}
	// A structured blocker — the App lacks a permission, a CLA must be
	// signed — is not a question the hive can answer: a direction would
	// un-park the issue only for the agent to re-park it with the same
	// reason (hivecommons/hive#14976). Say what would unblock it instead
	// and write nothing (hivecommons/hive#15099).
	if in.Kind == delegatedecision.KindIssue {
		if b := s.delegatedBlocker(ctx, repoFull, number, s.delegatedCommentTexts(ctx, repoFull, number)); b != nil {
			held := len(holdLabels(in.Labels, s.delegateHiveID())) > 0
			bctx := s.blockerOptionsContext()
			if blocker.Kind(b.Kind) == blocker.CapabilityWorkflowsPermission {
				bctx.ParkingAgent = stageTrackerAgentLane(in.Labels)
				bctx.WorkflowsLane, bctx.WorkflowsGranted = s.workflowsHandoffState(ctx, repoFull, in.Labels)
				if lane := bctx.WorkflowsLane; !held && lane != "" {
					text := "Hand the workflow change to `" + lane + "`, whose token can push workflow files."
					d := delegatedecision.Decision{Verdict: delegatedecision.VerdictDirection, Rule: "workflows-handoff", Text: text, Rationale: text}
					res, err := s.executeWorkflowsHandoff(ctx, repoFull, number, user, lane, in.Labels, true)
					action := auditRepoItemDecisionDelegated
					if err != nil {
						action += "_failed"
					}
					s.audit.LogRecord(user, action, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType, "rule", d.Rule, "lane", lane, "decision", text), "", repoFull, number)
					return delegatedOutcome{Decision: &d, Result: &res, Err: err}
				}
			}
			res := blockerNoEffectResult(rowActionTarget(repoFull, rowActionTargetIssue, number), *b, held, bctx)
			d := delegatedecision.Decision{Verdict: delegatedecision.VerdictRefused, Rule: "blocker:" + b.Kind, Text: res.Outcome, Rationale: res.Outcome, KeepsPark: true}
			notes := []string{"blocked: " + b.Short + "; nothing written"}
			s.audit.LogRecord(user, auditRepoItemDecisionDelegated, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType,
				"verdict", string(d.Verdict), "rule", d.Rule, "actions", "", "noop", "no-effect:blocker:"+b.Kind, "policy", delegatedecision.PolicyName, "decision", d.Text), "", repoFull, number)
			return delegatedOutcome{Decision: &d, Notes: notes, Result: &res}
		}
	}
	// A PR at 090 held only for its author's trust is decided here: approve
	// when nothing is wrong with it, adopt otherwise (hivecommons/hive#15173).
	// Any other 090 PR is one no policy run changes, so answer at once in
	// plain words with the actions that do (hivecommons/hive#15078).
	d, deciderNotes, humanMergeDecided := s.delegatedHumanMergeDecision(in, req, user, mergerRole)
	if !humanMergeDecided {
		if out, ok := s.delegatedHumanMergeOutcome(repoFull, number, itemType, user, mergerRole, in, req); ok {
			return out
		}
		d, deciderNotes = s.decideDelegated(ctx, in)
	} else if d.Verdict == delegatedecision.VerdictApprove {
		deciderNotes = append(deciderNotes, s.admitDelegatedHumanMergeHead(ctx, repoFull, number, user))
	}
	// An adoption whose copy was closed unmerged (hivecommons/hive#15052)
	// overrides the policy: the recorded decision no longer stands, so the
	// answer is to re-adopt, not "already decided".
	var orphan orphanedAdoption
	if o, ok := s.delegatedOrphanedAdoption(ctx, repoFull, number, in, time.Now()); ok {
		orphan = o
		d = o.decision("#" + strconv.Itoa(number))
		deciderNotes = append(deciderNotes, fmt.Sprintf("adoption orphaned: hive's copy #%d is closed without merging", o.Dead))
	}
	// The same rule firing again on an item the hive already decided would
	// only repeat the comment: report it as a no-op instead of writing —
	// unless the recorded decision never took effect, in which case say so
	// in plain words with the options (hivecommons/hive#14822), or the
	// operator asked to re-run it. A re-adoption request older than the
	// latest adoption marker was carried out and then orphaned again
	// (hivecommons/hive#15052): it is not a repeat.
	comments := s.delegatedCommentsOnce(ctx, repoFull, number)
	prior := delegatedPriorStateFrom(comments, d.Rule)
	if prior.Found && prior.Head == "" {
		// The head the decision was recorded against comes from the
		// let-hive-decide ledger entry, so "a new commit since the ask" is a
		// concrete fact rather than a guess.
		if st := s.operatorActions(); st != nil {
			if acts := st.List(repoFull, number); len(acts) > 0 {
				prior.Head = acts[len(acts)-1].HeadSHA
			}
		}
	}
	if prior.Kept && !d.KeepsPark {
		deciderNotes = append(deciderNotes, "the earlier decision only recommended a step; this one takes it")
		prior = delegatedPriorState{}
	}
	if prior.Found && !req.Force {
		// A park label put back after the recorded decision is a new ask,
		// not that decision failing to take effect (hivecommons/hive#15021:
		// approve at 20:41Z lifted 045; the scanner re-parked at 01:16Z
		// with its own question; the dedup then called the fresh park
		// "decided, but it hasn't taken effect" for hours).
		// A decision that kept the park never lifted the label, so a label
		// event after it is not a new ask: re-deciding an operator-action
		// self-report must not post the same direction again (the #15021
		// loop); it answers "already decided; waiting on <who>".
		if repark, ok := s.delegatedReparkedAfter(ctx, repoFull, number, prior.At); ok && !d.KeepsPark {
			deciderNotes = append(deciderNotes, "parked again at "+repark.At.UTC().Truncate(time.Second).Format(time.RFC3339)+" ("+repark.Label+") after the decision recorded at "+prior.At.UTC().Truncate(time.Second).Format(time.RFC3339)+": a new ask, deciding anew")
			prior = delegatedPriorState{}
		} else if !d.KeepsPark && delegatedParkedAgain(in, prior, comments, s.deps.GHClient.IsOwnAcceptedDecisionReply) {
			deciderNotes = append(deciderNotes, "the park was lifted after the decision recorded at "+prior.At.UTC().Truncate(time.Second).Format(time.RFC3339)+" and a park label is on the issue again: a new ask, deciding anew")
			prior = delegatedPriorState{}
		}
	}
	if prior.Found && !req.Force {
		state := s.delegatedUnparkedIssueState(in, prior, delegatedDecisionNow())
		if state == delegatedIssueAsksAgain && d.KeepsPark {
			// It keeps asking because the decision left it to a person: the
			// same comment again would say nothing new.
			state = delegatedIssueUnknown
		}
		switch state {
		case delegatedIssueAsksAgain:
			deciderNotes = append(deciderNotes, "the issue is not parked and its row asks for a decision again after the one recorded at "+prior.At.UTC().Truncate(time.Second).Format(time.RFC3339)+": deciding anew")
			prior = delegatedPriorState{}
		case delegatedIssueReleased:
			res := rowActionNoopResult(rowActionTarget(repoFull, rowActionTargetIssue, number), "the issue no longer waits on a decision; hive recorded it", prior.At, "")
			res.Rule = d.Rule
			s.audit.LogRecord(user, auditRepoItemDecisionDelegated, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType,
				"verdict", string(d.Verdict), "rule", d.Rule, "actions", "", "noop", "already-released", "policy", delegatedecision.PolicyName, "decision", d.Text), "", repoFull, number)
			return delegatedOutcome{Decision: &d, Notes: append(deciderNotes, "already released; nothing written"), Result: &res}
		}
	}
	if prior.Found && !req.Force && (orphan.Dead == 0 || prior.At.After(orphan.MarkerAt)) {
		kind := rowActionTargetIssue
		if in.Kind == delegatedecision.KindPR {
			kind = rowActionTargetPR
		}
		now := delegatedDecisionNow()
		timeout := s.delegatedEffectTimeout()
		why := s.delegatedStuckWhy(in, d, req, prior)
		// A recorded decision whose park label never came off is the one state
		// the operator cannot leave from the row: every label-derived
		// derivation reads stage/045 as the reason the issue is parked, so the
		// item re-parks and the sweep strips the stage the decision added
		// (hivecommons/hive#22827, seen on hivecommons/crux#180). The un-park
		// is idempotent, so the repeat click runs it again through the audited
		// path instead of reporting that nothing changed.
		if why == delegatedecision.GlossaryParkLabelStuck {
			if _, err := s.deps.GHClient.RecordOperatorIssueDecision(ctx, repoFull, number, user, d.Text); err == nil {
				at := prior.At.UTC().Truncate(time.Second)
				res := RowActionResult{
					Action:  rowActionReleased,
					Target:  rowActionTarget(repoFull, rowActionTargetIssue, number),
					Rule:    delegatedecision.GlossaryParkLabelStuck,
					Outcome: "Lifted the `" + stagelabels.IssueNeedsDecision.Label() + "` park that outlived the decision recorded at " + at.Format(time.RFC3339) + "; an agent may now claim the issue.",
					Next:    "Nothing further to do: `" + ghpkg.HumanAckLabel + "` is applied and the recorded decision stands.",
				}
				res.AppliedAt = &at
				s.audit.LogRecord(user, auditRepoItemDecisionDelegated, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType,
					"verdict", string(d.Verdict), "rule", d.Rule, "actions", "unpark", "noop", "park-lifted", "policy", delegatedecision.PolicyName, "decision", d.Text), "", repoFull, number)
				return delegatedOutcome{Decision: &d, Notes: append(deciderNotes, "lifted the park label that outlived the recorded decision"), Result: &res}
			}
		}
		var authorLabels config.AuthorLabelsConfig
		if s.deps.Config != nil {
			authorLabels = s.deps.Config.Governor.Labels.Author
		}
		options := delegatedStuckOptions(in, d, mergerRole, why, authorLabels)
		res := delegatedDecisionEffectResult(rowActionTarget(repoFull, kind, number), in, d, s.delegatedHumanMerges(in), prior.At, now, timeout, why, options)
		notes := append(deciderNotes, "already applied; nothing written")
		noop := "already-applied"
		if res.Action == rowActionNoEffect {
			notes = append(notes, "decision has not taken effect ("+why+")", s.postDelegatedStalledComment(ctx, in, d, req, prior, why, options))
			noop = "no-effect:" + why
		}
		s.audit.LogRecord(user, auditRepoItemDecisionDelegated, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType,
			"verdict", string(d.Verdict), "rule", d.Rule, "actions", "", "noop", noop, "policy", delegatedecision.PolicyName, "decision", d.Text), "", repoFull, number)
		return delegatedOutcome{Decision: &d, Notes: notes, Result: &res}
	}
	s.logDelegatedLadder(repoFull, number, d)
	notes, execErr := s.executeDelegatedDecision(ctx, in, d, user, mergerRole)
	notes = append(deciderNotes, notes...)
	result := delegatedRowActionResultWith(in, d, notes, s.delegatedHumanMerges(in))
	if orphan.Dead > 0 && !orphan.Looped && execErr == nil {
		result.Outcome = delegatedOrphanOutcome(orphan.Dead)
	}
	kinds := make([]string, 0, len(d.Actions))
	for _, a := range d.Actions {
		kinds = append(kinds, string(a.Kind))
	}
	action := auditRepoItemDecisionDelegated
	if execErr != nil {
		action += "_failed"
	}
	detail := auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType,
		"verdict", string(d.Verdict), "rule", d.Rule, "actions", strings.Join(kinds, ","),
		"keeps_park", strconv.FormatBool(d.KeepsPark), "policy", delegatedecision.PolicyName, "decision", d.Text)
	if execErr != nil {
		detail = auditDetail("repo", repoFull, "number", strconv.Itoa(number), "verdict", string(d.Verdict), "rule", d.Rule, "error", execErr.Error())
	}
	s.audit.LogRecord(user, action, detail, "", repoFull, number)
	return delegatedOutcome{Decision: &d, Notes: notes, Result: &result, Err: execErr}
}

// gatherDelegatedInput reads what the decider needs from GitHub. The reads
// that do not depend on one another run side by side
// (delegated_gather_parallel.go).
func (s *Server) gatherDelegatedInput(ctx context.Context, repoFull string, number int, itemType string, req delegatedDecisionRequest) (delegatedecision.Input, error) {
	in, _, err := s.gatherDelegatedInputWith(ctx, repoFull, number, itemType, req, delegatedGatherOpts{})
	return in, err
}

// delegatedRequestReasons is the row's park reason and lit-chevron caption,
// trimmed and deduplicated, in that order: the reasons the policy reads. The
// live gather and the board preview both fill Input.Reasons with it, so the
// two paths cannot drift apart.
func delegatedRequestReasons(req delegatedDecisionRequest) []string {
	var reasons []string
	reason := strings.TrimSpace(req.Reason)
	if reason != "" {
		reasons = append(reasons, reason)
	}
	if c := strings.TrimSpace(req.Caption); c != "" && c != reason {
		reasons = append(reasons, c)
	}
	return reasons
}

// delegatedIssueQuestion is the row's own question for an issue: the lit
// chevron's caption the request carried. The dialog states the item's own
// question and reason (hivecommons/hive#27810), so the decider reads it as
// its Question; the classification is unchanged, as the same words already
// travel among the reasons.
func delegatedIssueQuestion(req delegatedDecisionRequest) string {
	return strings.TrimSpace(req.Caption)
}

// gatherDelegatedInputWith is gatherDelegatedInput with the preview's read
// bounds; the report names any optional signal it gave up on.
func (s *Server) gatherDelegatedInputWith(ctx context.Context, repoFull string, number int, itemType string, req delegatedDecisionRequest, opts delegatedGatherOpts) (delegatedecision.Input, delegatedGatherReport, error) {
	client := s.deps.GHClient
	api := client.GoGitHub()
	owner, repoName, _ := strings.Cut(repoFull, "/")
	in := delegatedecision.Input{Repo: repoFull, Number: number, Kind: delegatedecision.KindIssue, ContributorOnline: true}
	var report delegatedGatherReport
	var push adoptedPushFacts
	in.Reasons = delegatedRequestReasons(req)
	in.OwnerConfirmed = delegatedCloseConfirmed(req.Chosen)
	// A row the board lists as a PR is read as issue and PR at once: the
	// two reads do not depend on each other.
	pull := delegatedPullAhead(ctx, api, owner, repoName, number, itemType == "pr")
	issue, _, err := api.Issues.Get(ctx, owner, repoName, number)
	if err != nil {
		pull.discard()
		return in, report, fmt.Errorf("reading %s#%d: %w", repoFull, number, err)
	}
	if issue.GetState() != "" && !strings.EqualFold(issue.GetState(), "open") {
		pull.discard()
		return in, report, &delegatedItemNotOpenError{Ref: fmt.Sprintf("%s#%d", repoFull, number), State: strings.ToLower(issue.GetState())}
	}
	in.Title = issue.GetTitle()
	in.Body = issue.GetBody()
	for _, l := range issue.Labels {
		in.Labels = append(in.Labels, l.GetName())
	}
	author := strings.TrimSpace(issue.GetUser().GetLogin())
	in.Author = author
	in.HiveAuthored = client.IsHiveAuthorLogin(author)
	in.TrustedAuthor = in.HiveAuthored
	if !issue.IsPullRequest() && itemType != "pr" {
		in.HumanOnly = issueHumanOnlyAsk(s.deps.Config, repoFull, in.Labels, in.Body)
	}
	if issue.IsPullRequest() || itemType == "pr" {
		in.Kind = delegatedecision.KindPR
		pr, err := pull.get()
		if err != nil {
			return in, report, fmt.Errorf("reading PR %s#%d: %w", repoFull, number, err)
		}
		if report, err = s.gatherDelegatedPRFacts(ctx, repoFull, number, pr, &in, &push, req, opts); err != nil {
			return in, report, err
		}
	} else {
		// A plain issue never reads the PR: release the ahead read's
		// context registration now, or it leaks on the parent (which can
		// be the server-lifetime deps.Ctx) once per issue decision.
		pull.discard()
		// The row's own question — the lit chevron's caption the request
		// carried (a worker's finding, a park's question) — so the decision
		// and its dialog can state the item's own words
		// (hivecommons/hive#27810). It changes no classification: the same
		// words already travel among the reasons.
		in.Question = delegatedIssueQuestion(req)
		comments := delegatedIssueComments(ctx, api, owner, repoName, number)
		in.Options, in.RecommendedOption = client.IssueDecisionOptions(in.Body, issue.GetUser(), comments)
		// A later comment by a person with write access that recommends
		// differently keeps the choice with a person
		// (hivecommons/hive#26502), and a closed PR the recommended option
		// names is said so in the preview.
		in.ConflictingRecommendation = client.IssueDecisionConflictNote(in.Body, issue.GetUser(), comments)
		in.RecommendedOptionClosedPRs = client.IssueDecisionClosedPRRefs(ctx, owner, repoName, in.Options, in.RecommendedOption)
	}
	s.finishDelegatedInput(ctx, req, &in, &push)
	return in, report, nil
}

// finishDelegatedInput fills in what the hive derives from its own records
// (the stage store, the blocker ledger, the config) once the item's own facts
// are in, whether they were read from GitHub or from the board.
func (s *Server) finishDelegatedInput(ctx context.Context, req delegatedDecisionRequest, in *delegatedecision.Input, push *adoptedPushFacts) {
	repoFull, number, reason := in.Repo, in.Number, strings.TrimSpace(req.Reason)
	sentinel := s.sentinelLabel()
	for _, l := range in.Labels {
		if strings.EqualFold(strings.TrimSpace(l), sentinel) {
			in.SentinelAlert = true
		}
	}
	if in.SentinelReason == "" {
		in.SentinelReason = strings.TrimSpace(req.SentinelReason)
	}
	lowerReason := strings.ToLower(reason)
	if in.Kind == delegatedecision.KindPR && in.HiveAuthored && s.hiveSupersedingAutoMerge() {
		in.HiveSuperseding = ghpkg.HiveSupersedingPR(true, in.Body)
		in.HiveSupersederHardStop = stagelabels.HiveSupersederHardStopReason(reason)
	}
	in.AdoptionStalled = strings.HasPrefix(lowerReason, stagelabels.LaneReasonAdoptionStalledPrefix)
	if in.Kind == delegatedecision.KindPR && !in.HiveAuthored {
		in.AdoptionGraceElapsed = s.delegatedAdoptionGraceElapsed(repoFull, number)
	}
	if strings.Contains(lowerReason, stageengineprstage.ContributorLaneReasonWorkflowPath) {
		in.WorkflowPath = true
	}
	in.ReporterTrustHold = strings.Contains(lowerReason, "reporter-trust") || strings.Contains(lowerReason, "reporter trust")
	var dcoRec stagelabels.Record
	var dcoRecOK bool
	if in.Kind == delegatedecision.KindPR && !in.HiveAuthored {
		dcoRec, dcoRecOK = s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number))
	}
	in.DCOMissing = delegatedDCOMissing(reason, dcoRec, dcoRecOK, in.HeadSHA)
	if in.Kind == delegatedecision.KindIssue {
		in.Advisory = delegatedAdvisoryChecklist(in.Labels, in.Body)
		in.VerifiedDone = s.delegatedVerifiedDoneAsk(repoFull, number, in.Labels)
	}
	// Only an item the capability-gap rule would hold costs the probe.
	if delegatedecision.CapabilityGap(*in) {
		in.WorkflowsPushable = s.delegatedWorkflowsPushable(ctx, repoFull)
	}
	if in.Kind == delegatedecision.KindPR && in.AdoptedByHive {
		push.WorkflowPath = in.WorkflowPath
		recordedAdoptedPush(s.stageStoreOrShared(), repoFull, number, in.HeadSHA, push)
		in.AdoptedPushRefused = push.Refusal()
	}
}

// delegatedWorkflowsPushable reports whether the hive can land a
// .github/workflows change in repoFull. An enabled lane whose token carries
// the Workflows permission must serve the repository
// (config.WorkflowsCapableLane), and the App installation must grant
// `workflows: write`. Anything unknown (no such lane, no App auth, a failed
// probe) is false, so the park stays as before.
func (s *Server) delegatedWorkflowsPushable(ctx context.Context, repoFull string) bool {
	if s.deps == nil || s.deps.Config == nil || s.deps.Config.WorkflowsCapableLane(repoFull) == "" {
		return false
	}
	info, err := installationPermissionProbe(ctx, s.deps.GHAppAuth)
	return err == nil && info.Granted(blocker.CapabilityWorkflowsPermission.Permission(), "write")
}

// verifiedDoneLabels are the labels whose row asks "the hive verified this is
// done, close it?": the four decisionForVerifyClose admits — the scanner's
// verify-close and the ownership pass's already-done, covered-by-pr and
// likely-done verdicts (#26500). The likely-done rest's own ask
// (decisionForLikelyDoneIssue) shares the label and asks the same close
// question, so it is answered the same way. An ownership reason that says
// verified-done while the issue carries none of these labels is a stale
// enumeration: the ask is not recognised until the row catches up, so
// Approve never closes an issue whose verified-done label is already gone.
var verifiedDoneLabels = []string{ghpkg.VerifyCloseLabel, ownershipLabelAlreadyDone, ownershipLabelCoveredByPR, ownershipLabelLikelyDone}

// delegatedVerifiedDoneAsk reports whether that is the question pending on
// the issue's row, for a label the issue still carries.
func (s *Server) delegatedVerifiedDoneAsk(repoFull string, number int, labels []string) bool {
	if !slices.ContainsFunc(verifiedDoneLabels, func(l string) bool { return stageTrackerHasLabel(labels, l) }) {
		return false
	}
	it, ok := s.stageTrackerItemFor(repoFull, number)
	return ok && stageTrackerAsksVerifiedDone(it, labels)
}

// stageTrackerAsksVerifiedDone reports a row that asks whether to close an
// issue the hive verified as done, for a label among labels.
func stageTrackerAsksVerifiedDone(it StageTrackerItem, labels []string) bool {
	return it.Kind == "issue" && it.DecisionNeeded != nil && slices.ContainsFunc(verifiedDoneLabels, func(l string) bool {
		return it.DecisionNeeded.BlockerReason == "label:"+l && stageTrackerHasLabel(labels, l)
	})
}

// delegatedAdvisoryChecklist is the advisory block of a hive advisory issue
// (hivecommons/hive#15754): the same classification the tracker draws
// (stageTrackerAdvisoryFor), with the checklist's progress. nil for an
// ordinary issue.
func delegatedAdvisoryChecklist(labels []string, body string) *delegatedecision.AdvisoryChecklist {
	adv := stageTrackerAdvisoryFor(labels, body, nil)
	if adv == nil {
		return nil
	}
	return &delegatedecision.AdvisoryChecklist{Resolved: adv.Resolved, Total: adv.Total}
}

// delegatedAdoptionGraceElapsed reads the stage store: adoption at the PR's
// waiting head came due and the engine held it (hivecommons/hive#15038).
func (s *Server) delegatedAdoptionGraceElapsed(repoFull string, number int) bool {
	rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number))
	if !ok {
		return false
	}
	head := rec.TakeoverClock().Head
	return head != "" && rec.AdoptionBlocked(head) != ""
}

// delegatedSentinelReason is the sentinel reason the decider and its comment
// carry: the tracker row's own words ("changes 1 sensitive path(s)") followed
// by the paths the hive recorded for head, so the "reviewed, intended"
// rationale names the files, as the operator asked. The row's words stand
// alone when the hive holds no findings for that head.
func (s *Server) delegatedSentinelReason(repoFull string, number int, head, rowReason string) string {
	reason := strings.TrimSpace(rowReason)
	text := sentinelDetailsText(s.sentinelDetailsForHead(repoFull, number, head))
	switch {
	case text == "":
		return reason
	case reason == "":
		return text
	default:
		return reason + " — " + text
	}
}

// delegatedIssueCommentPages caps how much of a long thread is read for the
// park's options: the newest hive comment that lists them wins.
const delegatedIssueCommentPages = 5

// delegatedIssueComments reads an issue's comments, oldest first, for the
// options its park offers. A read error is not fatal: the options are then
// read from the body alone.
func delegatedIssueComments(ctx context.Context, api *gh.Client, owner, repoName string, number int) []*gh.IssueComment {
	var out []*gh.IssueComment
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: delegatedDecisionGatherLimit}}
	for page := 0; page < delegatedIssueCommentPages; page++ {
		comments, resp, err := api.Issues.ListComments(ctx, owner, repoName, number, opts)
		if err != nil {
			return out
		}
		out = append(out, comments...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out
}

// delegatedHeadCIState is what the head's checks say: green (every
// gating check passed), pending (some still running, none failed), or
// neither (a check failed, or none ever reported). red names the failed
// checks, read only when mergeable_state did not already say green.
type delegatedHeadCIState struct {
	green, pending bool
	red            []string
}

// delegatedHeadCI decides Input.CIGreen / CIPending for the PR under
// decision. mergeable_state alone cannot carry it: GitHub reports "blocked"
// both for a missing required review and for red required checks,
// "unstable" whenever ANY context is pending or failing — a non-required
// merge-metadata context like tide included — and "unknown" / "behind" /
// "" say nothing about the head at all. Only "clean" and "has_hooks"
// assert a green head; every other state is settled from the head's
// combined status and check runs (meta contexts excluded, the way
// gatherDelegatedPRContext settles a competing PR): green is no red,
// nothing pending and at least one green result; pending is no red with
// a check still running. hivecommons/hive#15722 read "unstable" as red
// while every check on the head was green and only tide was pending, and
// the preview told the operator "CI is red".
func delegatedHeadCI(ctx context.Context, api *gh.Client, owner, repoName string, pr *gh.PullRequest, state string) (delegatedHeadCIState, error) {
	if state == "clean" || state == "has_hooks" {
		return delegatedHeadCIState{green: true}, nil
	}
	sha := strings.TrimSpace(pr.GetHead().GetSHA())
	if sha == "" {
		return delegatedHeadCIState{}, nil
	}
	summary, err := ghpkg.SummarizeCommitChecks(ctx, api, owner, repoName, sha)
	if err != nil {
		return delegatedHeadCIState{}, err
	}
	return delegatedHeadCIOf(ghpkg.ExtractPRLabels(pr.Labels), summary), nil
}

// delegatedHeadCIOf settles the head's CI from its check summary. A check
// that needs-human alone keeps red (github.HeldPolicyChecks:
// native-queue-policy) is not a CI failure: no push turns it green, and it
// goes green by itself when the label comes off. The row has left it out
// since hivecommons/hive#26629; counted here, the plan answered "make CI
// green" for a head with nothing to fix, and the workers sent to it ended
// their turns without a commit (hivecommons/hive#26750). With that check as
// the only red one, the head is as green as its other checks say.
func delegatedHeadCIOf(labels []string, summary ghpkg.CommitChecksSummary) delegatedHeadCIState {
	if red := ghpkg.WithoutHeldPolicyChecks(labels, summary.Red); len(red) > 0 {
		return delegatedHeadCIState{red: append([]string(nil), red...)}
	}
	return delegatedHeadCIState{green: summary.Pending == 0 && summary.Green > 0, pending: summary.Pending > 0}
}

// delegatedChangesRequestedBy lists the maintainers whose standing review
// on the PR asks for changes: GitHub's reviewDecision is CHANGES_REQUESTED
// while one stands, and the merge stays blocked whatever the hive
// approves. Only a login's latest opinionated review counts (APPROVED,
// CHANGES_REQUESTED, DISMISSED), so a dismissal or a later approval
// clears it, as latestTrustedHumanReview reads it; only a maintainer's
// (owner, member, collaborator) request blocks the merge. The hive's own
// review is the swarm's verdict, read from the review artifact instead.
// onOlder is the part of by whose change request names a commit that is not
// head.
func (s *Server) delegatedChangesRequestedBy(ctx context.Context, api *gh.Client, owner, repoName string, number int, head string) (by, onOlder []string, err error) {
	latest := map[string]*gh.PullRequestReview{}
	opts := &gh.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := api.PullRequests.ListReviews(ctx, owner, repoName, number, opts)
		if err != nil {
			return nil, nil, err
		}
		for _, rv := range reviews {
			login := strings.TrimSpace(rv.GetUser().GetLogin())
			switch strings.ToUpper(strings.TrimSpace(rv.GetState())) {
			case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
				if login != "" {
					latest[strings.ToLower(login)] = rv
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, rv := range latest {
		login := rv.GetUser().GetLogin()
		if !strings.EqualFold(rv.GetState(), "CHANGES_REQUESTED") || s.deps.GHClient.IsHiveAuthorLogin(login) {
			continue
		}
		switch strings.ToUpper(rv.GetAuthorAssociation()) {
		case "OWNER", "MEMBER", "COLLABORATOR":
			by = append(by, login)
			if commit := strings.TrimSpace(rv.GetCommitID()); commit != "" && !strings.EqualFold(commit, strings.TrimSpace(head)) {
				onOlder = append(onOlder, login)
			}
		}
	}
	sort.Strings(by)
	return by, onOlder, nil
}

// gatherDelegatedRecordedPark reads what the stage engine recorded about
// the PR — the reason it parked it, whether the hive adopted it in place,
// and the reviewer verdict on its head — so the delegate decides on the
// same facts the 085 entry comment named, not only on the words the
// tracker row sent along (hivecommons/hive#15722: the row said reviewer
// requires_human / high-risk, the plan said "CI is red").
func (s *Server) gatherDelegatedRecordedPark(repoFull string, number int, head string, in *delegatedecision.Input) {
	head = strings.TrimSpace(head)
	recorded := ""
	if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number)); ok {
		recorded = strings.TrimSpace(rec.Reason)
		if recorded != "" && !slices.Contains(in.Reasons, recorded) {
			in.Reasons = append(in.Reasons, recorded)
		}
		in.AdoptedByHive = rec.AdoptionLive(head)
		// The idle clock's abandoned flag (governor.labels.stage.abandon_after)
		// feeds the recommend-only abandoned-stale rule.
		if !in.HiveAuthored && rec.Abandoned() {
			in.Abandoned = true
			in.AbandonedReason = abandonedRowReason(rec, time.Now())
		}
	}
	for _, r := range in.Reasons {
		lower := strings.ToLower(r)
		if strings.Contains(lower, stageengineprstage.ContributorLaneReasonAdoptedByHive) {
			in.AdoptedByHive = true
		}
		if stagelabels.ReasonClass(lower) == stageengine.StageReasonVerdictRequiresHuman || strings.Contains(lower, "requires_human") {
			in.ReviewerRequiresHuman = true
		}
	}
	// The adjudicator's hand-off that still stands for this head: the
	// decider answers it in the verdict's own terms instead of directing a
	// worker at the head (hivecommons/hive#28783). Both the GitHub gather
	// and the board gather come through here with the labels and the head
	// they know. The confirm flag is the ruling's candidate (setting_off is
	// the only kept code whose hold may be the hive's own): the GitHub
	// gather attributes the hold before the decider acts, and the board
	// gather, which reads nothing from the forge, clears it.
	if in.Kind == delegatedecision.KindPR {
		if step, confirm, standing := s.delegatedReviewerHandoff(repoFull, number, head, in.Labels); standing {
			in.ReviewerHandoff, in.ReviewerHandoffStep, in.ReviewerHandoffConfirm = true, step, confirm
		}
	}
	if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number)); ok && !in.AdoptedByHive {
		// A fork head the adoption engine declined (and the hive has not
		// adopted): the ladder must not decide an adoption it cannot take.
		in.ForkRehomeRefused = rec.ForkRehomeRefused(head)
	}
	art, err := review.LoadArtifact("")
	if err != nil {
		return
	}
	// The swarm's verdict on exactly this head, with no fallback to an
	// older head: a change request on it holds the head back from the
	// merge queue (delegatedecision.Input.ChangeRequest).
	atHead := stageTrackerVerdictLookup(&art)
	if a, ok := atHead(repoFull, number, head); ok {
		in.HeadReviewVerdict = string(a.Verdict)
	} else if _, short, _ := strings.Cut(repoFull, "/"); short != "" {
		if a, ok := atHead(short, number, head); ok {
			in.HeadReviewVerdict = string(a.Verdict)
		}
	}
	lookup := stageTrackerDecisionVerdictLookup(&art)
	agg, ok := lookup(repoFull, number, head, in.ReviewerRequiresHuman)
	if !ok {
		_, short, _ := strings.Cut(repoFull, "/")
		agg, ok = lookup(short, number, head, in.ReviewerRequiresHuman)
	}
	if !ok {
		return
	}
	if agg.RequiresHuman || agg.DecisionRequested {
		in.ReviewerRequiresHuman = true
	}
	if in.Question == "" {
		in.Question = strings.TrimSpace(agg.DecisionQuestion)
	}
	in.ReviewerFinding = strings.TrimSpace(agg.DecisionFinding)
	in.SecurityFinding = delegatedSecurityFinding(agg)
	in.SecurityRequiresPerson = agg.SecurityRequiresPerson()
	// Condition 1 of the read-only workflow permission release
	// (hivecommons/hive#27328): the security perspective is the sole
	// holdout and the review recorded nothing against the head. The proof
	// from the change lands on SecurityReadOnlyScopes in the PR gather.
	in.SecuritySoleHoldout = securityHoldIsBare(agg)
	in.SecurityHoldSoaked = s.securityHoldSoaked(agg, time.Now())
}

// delegatedSecurityFinding: the reviewer's finding is the security
// review's own — that perspective withheld approval, or the finding names
// a security / credentials question. The reviewer's generic high-risk
// marker alone is not one: it is a risk-class flag the fixer addresses.
func delegatedSecurityFinding(agg review.Aggregate) bool {
	if agg.Perspectives[review.PerspectiveSecurity] == review.VerdictRequiresHuman {
		return true
	}
	lower := strings.ToLower(agg.DecisionFinding)
	for _, term := range []string{"security", "credential", "secret", "permission", "privilege", "vulnerab", "insecure", "malicious", "supply chain", "supply-chain"} {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

// delegatedWorkflowPath reports whether the pull request's changed files
// edit a fenced file — the one list every merge path reads
// (automerge.AdoptionWorkflowFenced): a CI workflow / action definition, a
// workflow boundary guard rule file, or a pinned workflow golden file,
// renamed files counting under their old path too. The adoption fence
// refuses to publish such edits from the hive, so an adopt-supersede on
// the PR cannot execute (hivecommons/hive#15188, #28724).
func delegatedWorkflowPath(files []*gh.CommitFile) bool {
	changed := make([]intent.ChangedFile, 0, len(files))
	for _, f := range files {
		if f == nil {
			continue
		}
		changed = append(changed, intent.ChangedFile{Filename: f.GetFilename(), PreviousFilename: f.GetPreviousFilename()})
	}
	return automerge.AdoptionWorkflowFenced(changed)
}

// delegatedLowRiskPath reports a file whose change the policy calls low-risk:
// CI / workflow config, docs and text, changelog fragments.
func delegatedLowRiskPath(path string) bool {
	p := strings.ToLower(strings.TrimSpace(path))
	switch {
	case strings.HasPrefix(p, ".github/"), strings.HasPrefix(p, "docs/"), strings.Contains(p, "/docs/"),
		strings.HasPrefix(p, "changelog.d/"), strings.HasSuffix(p, ".md"), strings.HasSuffix(p, ".txt"),
		strings.HasSuffix(p, ".yml") && strings.Contains(p, "ci"), strings.HasSuffix(p, ".yaml") && strings.Contains(p, "ci"):
		return true
	}
	return false
}

const delegatedApprovalReportingTimeout = 15 * time.Second

// delegatedParkLiftTimeout bounds the park-label lift, which runs on a
// context detached from the decision's own (hivecommons/hive#19256).
const delegatedParkLiftTimeout = 15 * time.Second

// executeDelegatedDecision runs the allowed actions through the existing
// GitHub helpers. It stops at the first failure and reports what landed.
func (s *Server) executeDelegatedDecision(ctx context.Context, in delegatedecision.Input, d delegatedecision.Decision, user string, mergerRole bool) (notes []string, execErr error) {
	return s.executeDelegatedDecisionAs(ctx, in, d, user, mergerRole, false)
}

// executeDelegatedDecisionAs is executeDelegatedDecision. unattended says that
// nobody pressed "Let hive decide": the hive carries out a step it may take by
// itself (simple_auto_action.go) and user is the hive's own ID, which is not a
// GitHub login. What it posts then names no requester and mentions nobody for
// the decision; the ledger and audit entries still carry user.
func (s *Server) executeDelegatedDecisionAs(ctx context.Context, in delegatedecision.Input, d delegatedecision.Decision, user string, mergerRole, unattended bool) (notes []string, execErr error) {
	client := s.deps.GHClient
	repoFull, number := in.Repo, in.Number
	hiveID := s.delegateHiveID()
	marker := delegatedecision.Marker(hiveID)
	commentOpts := s.delegatedCommentOptions(in)
	requester := user
	if unattended {
		requester = ""
	}
	if in.Kind == delegatedecision.KindPR && d.Verdict == delegatedecision.VerdictDirection && d.Rule == delegatedecision.RuleAdoptedFixer {
		// The relay routes by its own ownership check, stricter than
		// in.AdoptedByHive: the comment promises the hive's fixer only when
		// the relay will carry the direction to it.
		commentOpts.HiveFixerConfirmed = client.PullRequestDirectionReachesHiveFixer(ctx, repoFull, number)
	}
	comment := delegatedecision.CommentBodyWith(d, hiveID, requester, commentOpts)
	if d.Verdict == delegatedecision.VerdictRefused {
		return append(notes, "refused: "+d.Rationale), nil
	}
	if in.Kind == delegatedecision.KindPR && d.Verdict == delegatedecision.VerdictApprove && d.Rule == delegatedecision.RuleSecurityReadOnlyScopes {
		// The owner's condition for the read-only workflow permission
		// release (hivecommons/hive#27328): every release names the exact
		// permission lines it let through, in its own audit row.
		s.audit.LogRecord(user, auditRepoItemDecisionDelegated+"_read_only_scopes",
			auditDetail("repo", repoFull, "number", strconv.Itoa(number), "head", in.HeadSHA, "scopes", strings.Join(in.SecurityReadOnlyScopes, ", ")), "", repoFull, number)
	}
	approvalApplied := false
	defer func() {
		if approvalApplied && execErr != nil {
			notes = append(notes, delegatedReportingStoppedNote+execErr.Error())
			s.audit.LogRecord(user, auditRepoItemDecisionDelegated+"_reporting_failed", auditDetail("repo", repoFull, "number", strconv.Itoa(number), "head", in.HeadSHA, "error", execErr.Error()), "", repoFull, number)
			execErr = nil // The authoritative decision did land; do not re-decide it.
		}
	}()
	// The hand-off confirmation applies its label transition before the
	// approval lifts needs-human — the failure ordering
	// releaseHiveNeedsHumanOnPR keeps — so a label write that fails leaves
	// the park standing and the next decision retries the whole transition
	// (hivecommons/hive#28783). It runs for every caller role: a read-write
	// click or a --no-merge decision carries the same transition out (its
	// approval is the /lgtm + /approve path), so the moved-head guard and
	// this ordering must not be the merger's alone — without them the
	// transition voided the hand-off label on a target that had moved, with
	// no retry and no needs-human lift, while the posted comment claimed
	// the confirmation had been carried out.
	labelsAppliedEarly := false
	if in.Kind == delegatedecision.KindPR && d.Verdict == delegatedecision.VerdictApprove && !d.KeepsPark && !in.SentinelAlert &&
		d.Rule == delegatedecision.RuleReviewerHandoffConfirmed {
		// The approval validates its target only after this transition,
		// so a head that moved between the gather and the click would
		// lose its hand-off label with no retry — on a head that has
		// since gone red that is fix-then-merge sending a worker, the
		// exact behaviour #28783 ends. Re-read the target first and
		// write nothing when it changed.
		if err := delegatedConfirmTargetUnchanged(ctx, client, in); err != nil {
			return notes, err
		}
		for _, action := range d.Actions {
			if action.Kind != delegatedecision.ActionLabelsAdd && action.Kind != delegatedecision.ActionLabelsRemove {
				continue
			}
			note, err := applyDelegatedLabelActions(ctx, client, repoFull, number, action)
			if err != nil {
				return notes, err
			}
			notes = append(notes, note)
		}
		labelsAppliedEarly = true
	}
	if in.Kind == delegatedecision.KindPR && mergerRole && d.Verdict == delegatedecision.VerdictApprove && !d.KeepsPark && !in.SentinelAlert {
		for _, action := range d.Actions {
			if action.Kind != delegatedecision.ActionApproveReview {
				continue
			}
			if in.HeadSHA == "" || strings.TrimSpace(in.Author) == "" {
				return notes, errors.New("approval requires the head and author validated by the decider")
			}
			event, err := client.RecordOperatorPullRequestApprovalWith(ctx, repoFull, number, user, ghpkg.PullRequestApprovalOptions{
				HumanChangeRequests: repoItemDecisionChangeRequests(), LiftNeedsHuman: true,
				ExpectedHead: in.HeadSHA, ExpectedBodyDigest: review.PullRequestBodyDigest(in.Title, in.Body), ExpectedAuthor: in.Author,
				GuardSentinelLabel: s.sentinelLabel(), VerifyActorWrite: true, Delegated: true,
				Recorded: func(event ghpkg.PullRequestApprovalEvent) {
					approvalApplied = event.Recorded
					now := time.Now()
					s.delegatedJobs.mu.Lock()
					if job := s.delegatedJobs.jobs[delegatedJobKey(repoFull, number)]; job != nil {
						job.ApprovalRecordedAt = &now
						job.ApprovalHeadSHA = event.HeadSHA
					}
					s.delegatedJobs.mu.Unlock()
					// The receipt projects the applied approval immediately,
					// even while bounded optional reporting is still pending.
					s.settleOperatorAction(repoFull, number, &delegatedDecisionJob{Status: delegatedJobStatusDone, Decision: &d, ApprovalHeadSHA: event.HeadSHA})
				},
			})
			if err != nil {
				return notes, fmt.Errorf("recording validated approval: %w", err)
			}
			notes = append(notes, "native approval durably recorded on the validated head; all other merge gates remain")
			if event.ReportingError != "" {
				notes = append(notes, delegatedReportingIncompleteNote+event.ReportingError)
				s.audit.LogRecord(user, auditRepoItemDecisionDelegated+"_reporting_failed", auditDetail("repo", repoFull, "number", strconv.Itoa(number), "head", in.HeadSHA, "error", event.ReportingError), "", repoFull, number)
			}
			break
		}
	}
	if approvalApplied {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, delegatedApprovalReportingTimeout)
		defer cancel()
	}
	for _, a := range d.Actions {
		switch a.Kind {
		case delegatedecision.ActionCommentDecision:
			if err := client.CreateIssueComment(ctx, repoFull, number, comment); err != nil {
				return notes, fmt.Errorf("posting decision: %w", err)
			}
			notes = append(notes, "posted `/hive decision` with the delegated marker")
			if in.Kind == delegatedecision.KindIssue {
				_, err := client.RecordOperatorIssueDecision(ctx, repoFull, number, user, d.Text)
				switch {
				case errors.Is(err, ghpkg.ErrIssueNotParked) && delegatedDecisionResolves(d.Verdict) && !d.KeepsPark:
					// The row asked although no parking label was on the
					// issue (an issue_churn or partially-addressed hold): the
					// owner's answer is recorded as a standing direction, so
					// the holds that only restate older evidence step aside
					// (hivecommons/hive#26608). A comment alone released
					// nothing and the row kept asking.
					var held *ghpkg.DirectionHeldError
					switch _, derr := client.RecordOperatorIssueDirection(ctx, repoFull, number, user, d.Text); {
					case errors.As(derr, &held):
						notes = append(notes, "issue carried no parking label and is on hold (`"+held.Label+"`); comment only")
					case errors.Is(derr, ghpkg.ErrDirectionIssueClosed):
						notes = append(notes, "issue is closed; comment only")
					case derr != nil:
						return notes, fmt.Errorf("recording direction on un-parked issue: %w", derr)
					default:
						notes = append(notes, "issue carried no parking label; direction recorded, `"+ghpkg.HumanAckLabel+"` applied")
						s.noteDelegatedUnpark(repoFull, number)
					}
				case errors.Is(err, ghpkg.ErrIssueNotParked):
					notes = append(notes, "issue carried no parking label; comment only")
				case err != nil:
					return notes, fmt.Errorf("un-parking issue: %w", err)
				default:
					notes = append(notes, "parking labels lifted, `"+ghpkg.HumanAckLabel+"` applied")
					s.noteDelegatedUnpark(repoFull, number)
				}
			} else if d.Verdict == delegatedecision.VerdictDirection && (in.HiveAuthored || in.AdoptedByHive) {
				// The relay reads the adoption from the stage store itself: it
				// routes to the hive's fixer only while the hive owns and can
				// push the branch, else to the contributor's hive. The record is
				// marked as the delegate's, so a trusted approval of the head
				// after it supersedes it on every lane (foldRecordedDecision).
				if event, err := client.RecordOperatorPullRequestDecisionWith(ctx, repoFull, number, user, d.Text, repoItemDecisionChangeRequests(), ghpkg.PullRequestDecisionOptions{Delegated: true, Unattended: unattended}); err != nil && !errors.Is(err, ghpkg.ErrPullRequestNotHiveAuthored) {
					return notes, fmt.Errorf("recording PR direction: %w", err)
				} else if err == nil {
					switch {
					case event.ToContributor != "":
						notes = append(notes, "direction recorded for the contributor's hive")
					case event.AdoptedInPlace:
						notes = append(notes, "direction recorded for the hive's fixer")
					default:
						notes = append(notes, "direction recorded for the author agent")
					}
				}
			} else if d.Verdict == delegatedecision.VerdictDirection && in.Kind == delegatedecision.KindPR && in.PersonAuthored() {
				// A person's or owner's PR has no contributor hive to carry
				// the direction to, and the hive does not adopt it
				// (hivecommons/hive#15202). Keep the direction on the stage
				// record so the author's own relay can claim it on its next
				// ready instead of the row staying parked with nobody
				// assigned (hivecommons/hive#24343).
				if s.recordAuthorDirection(repoFull, number, in.HeadSHA, d.Text, user) {
					notes = append(notes, "direction recorded for the author's relay")
				}
			}
		case delegatedecision.ActionApproveReview:
			if in.Kind != delegatedecision.KindPR {
				continue
			}
			if in.SentinelAlert {
				notes = append(notes, "queue approval deferred: the sentinel label is cleared only by a person; once it is removed the approval follows")
				continue
			}
			if mergerRole {
				queued, err := client.QueuePRAutoMergeWithNoteResultAtHead(ctx, repoFull, number, user, marker, in.HeadSHA)
				if err != nil {
					return notes, fmt.Errorf("approving PR head: %w", err)
				}
				if queued.ReportingError != "" {
					notes = append(notes, "native approval recorded; Prow bridge incomplete: "+queued.ReportingError)
					s.audit.LogRecord(user, auditRepoItemDecisionDelegated+"_reporting_failed", auditDetail("repo", repoFull, "number", strconv.Itoa(number), "head", in.HeadSHA, "error", queued.ReportingError), "", repoFull, number)
				}
				switch {
				case queued.ReviewSubmitted && commentOpts.HumanMerges:
					notes = append(notes, "Approve review submitted on the head; auto-merge is off for this repo, so a person merges it once CI is green")
				case queued.ReviewSubmitted:
					notes = append(notes, "Approve review submitted on the head and queued for auto-merge (the engine merges per repo settings)")
				default:
					notes = append(notes, "queue attribution recorded on the hive's own head (the App cannot review its own pull request; native approval and all other gates are evaluated separately)")
				}
			} else {
				if _, err := client.RecordOperatorPullRequestApproval(ctx, repoFull, number, user); err != nil {
					return notes, fmt.Errorf("approving PR: %w", err)
				}
				if commentOpts.HumanMerges {
					notes = append(notes, "`/lgtm` + `/approve` recorded; auto-merge is off for this repo, so a person merges it once CI is green")
				} else {
					notes = append(notes, "`/lgtm` + `/approve` recorded; hive merges it on its next merge pass once CI is green and the head has soaked")
				}
			}
		case delegatedecision.ActionLabelsAdd, delegatedecision.ActionLabelsRemove:
			if labelsAppliedEarly {
				continue
			}
			note, err := applyDelegatedLabelActions(ctx, client, repoFull, number, a)
			if err != nil {
				return notes, err
			}
			notes = append(notes, note)
		case delegatedecision.ActionCloseDuplicate, delegatedecision.ActionCloseNotNow, delegatedecision.ActionCloseCompleted:
			// All share one comment-then-close path so the writeback
			// ratchet (pkg/writeback/testdata) sees no new write sites.
			notNow := a.Kind == delegatedecision.ActionCloseNotNow
			completed := a.Kind == delegatedecision.ActionCloseCompleted
			body := fmt.Sprintf("%s\n\nRationale: %s.\n\n_Closed by the hive as the owner's delegate (rule `%s`)._\n%s", a.Text, d.Rationale, d.Rule, marker)
			if in.Kind == delegatedecision.KindPR && d.Rule == delegatedecision.RuleAlreadyFixed {
				body = fmt.Sprintf("%s%s\n\nRationale: %s.\n\n_Closed by the hive as the owner's delegate (rule `%s`)._\n%s", a.Text, s.delegatedLeftBehind(ctx, repoFull, number, a.Target), d.Rationale, d.Rule, marker)
			}
			reason := "closed as duplicate of #" + strconv.Itoa(a.Target) + " by the hive delegate"
			what := "duplicate"
			stateReason := issueStateReasonNotPlanned
			if notNow || completed {
				if in.Kind != delegatedecision.KindIssue {
					return notes, fmt.Errorf("%s closes issues only", a.Kind)
				}
				body = comment
				reason = "declined for now by the hive delegate: no incident or recurrence justifies the cost yet"
				what = "not-now"
			}
			if completed {
				reason, what, stateReason = "advisory closed as completed by the hive delegate: its items are resolved", "advisory", issueStateReasonCompleted
				switch d.Rule {
				case delegatedecision.RuleVerifiedDone:
					reason, what = "closed as completed by the hive delegate: the hive verified it is done", "verified-done issue"
				case delegatedecision.RuleClaimAlreadyDone:
					reason, what = "closed as completed by the hive delegate: "+d.Rationale, "verified issue"
				}
			}
			if err := client.CreateIssueComment(ctx, repoFull, number, body); err != nil {
				return notes, fmt.Errorf("posting %s note: %w", what, err)
			}
			if in.Kind == delegatedecision.KindPR {
				if err := client.CloseSupersededPR(ctx, repoFull, number); err != nil {
					return notes, fmt.Errorf("closing superseded PR: %w", err)
				}
			} else if err := client.CloseIssue(ctx, repoFull, number, ghpkg.IssueCloseOptions{
				OverrideReason:          reason,
				SuppressOverrideComment: true,
				StateReason:             stateReason,
			}); err != nil {
				return notes, fmt.Errorf("closing %s: %w", what, err)
			}
			if completed && d.Rule == delegatedecision.RuleClaimAlreadyDone {
				notes = append(notes, "closed as completed (verified done)")
			} else if completed {
				notes = append(notes, "closed as completed ("+delegatedecision.RulePlain(d.Rule)+")")
			} else if notNow {
				notes = append(notes, "closed as not planned (declined for now)")
			} else {
				notes = append(notes, fmt.Sprintf("closed in favour of #%d", a.Target))
			}
		case delegatedecision.ActionLink:
			body := fmt.Sprintf("Cross-link: %s (#%d).\n%s", a.Text, a.Target, marker)
			if err := client.CreateIssueComment(ctx, repoFull, number, body); err != nil {
				return notes, fmt.Errorf("cross-linking: %w", err)
			}
			notes = append(notes, fmt.Sprintf("cross-linked #%d", a.Target))
		case delegatedecision.ActionAdoptSupersede:
			if in.Kind != delegatedecision.KindPR || in.HiveAuthored {
				return notes, fmt.Errorf("supersede adoption requires a contributor PR")
			}
			if in.PersonAuthored() {
				return notes, fmt.Errorf("a person pushed %s#%d themselves (@%s); the hive asks the author instead of adopting it", repoFull, number, in.Author)
			}
			if !s.stageAdoptionEnabled() {
				// The engine only consumes the request label with adoption
				// on; queuing it would be a silent no-op with a stale label.
				return notes, fmt.Errorf("supersede adoption requires governor.labels.stage.adoption to be enabled on this hive")
			}
			if err := client.EnsureIssueLabel(ctx, repoFull, delegatedecision.LabelAdoptSupersede, "5319e7", "Owner-delegate request: adopt now in supersede mode"); err != nil {
				return notes, fmt.Errorf("ensuring adoption request label: %w", err)
			}
			if err := client.AddLabels(ctx, repoFull, number, []string{delegatedecision.LabelAdoptSupersede}); err != nil {
				return notes, fmt.Errorf("queuing supersede adoption: %w", err)
			}
			if d.Rule == delegatedecision.RuleAdoptNow {
				// Grace already elapsed: run it as Adopt now — the forced
				// mark bypasses presence and maintainer_policy and the
				// sweep is nudged (api_repo_item_decision_reroute.go).
				store := s.stageStoreOrShared()
				key := stagelabels.Key(repoFull, number)
				ensureStageRecord(store, key)
				by := user
				if unattended {
					// Nobody asked: it runs under the guards of the hive's own
					// takeovers and never as an operator's Adopt now
					// (hivecommons/hive#28269).
					by = stagelabels.AdoptForcedByAbandoned
				}
				store.NoteAdoptionForced(key, by, time.Now())
				if superseding := s.nudgeSweepAndAwaitAdoption(ctx, store, key, repoFull, number); superseding > 0 {
					notes = append(notes, fmt.Sprintf("adopted now → #%d (hive's copy)", superseding))
				} else {
					notes = append(notes, "adoption forced (adopt-now): the hive opens its copy on the pass now running")
				}
				break
			}
			notes = append(notes, "supersede adoption queued for the adoption engine's next pass")
		case delegatedecision.ActionRecommendOnly:
			if err := client.CreateIssueComment(ctx, repoFull, number, comment); err != nil {
				return notes, fmt.Errorf("posting recommendation: %w", err)
			}
			park := delegatedecision.LabelNeedsDecision
			if in.Kind == delegatedecision.KindIssue {
				park = delegatedecision.LabelIssueNeedsDecision
			}
			if delegatedecision.IsEarlyStageRule(d.Rule) {
				notes = append(notes, "outcome posted")
			} else if d.Verdict == delegatedecision.VerdictOperatorAction {
				notes = append(notes, "operator direction posted; `"+park+"` kept, no approved-direction, no implementer")
			} else {
				notes = append(notes, "recommendation posted; `"+park+"` kept for the owner")
			}
		}
	}
	if lifted := s.liftDelegatedParkLabels(ctx, in, d); len(lifted) > 0 {
		notes = append(notes, "park labels lifted: "+strings.Join(lifted, ", "))
	}
	for _, r := range d.Refusals {
		notes = append(notes, "refused: "+r)
	}
	return notes, nil
}

// delegatedParkLabels are the labels that asked a person to decide and
// that a resolving delegated decision answers: the needs-human ask and the
// 085 needs-decision stage label (PR and issue forms). `hold` is never
// among them.
var delegatedParkLabels = []string{config.DefaultNeedsHumanLabel, stagelabels.NeedsDecision.Label(), ghpkg.NeedsDecisionStageLabel}

// delegatedDecisionResolves reports whether verdict settles the park
// (approve / direction / adopt / close); recommend-only, owner-only and
// refused keep the item with the person.
func delegatedDecisionResolves(v delegatedecision.Verdict) bool {
	switch v {
	case delegatedecision.VerdictApprove, delegatedecision.VerdictDirection, delegatedecision.VerdictAdoptSupersede,
		delegatedecision.VerdictCloseDuplicate, delegatedecision.VerdictCloseSuperseded,
		delegatedecision.VerdictQuarantineFlaky, delegatedecision.VerdictAcceptRatchet, delegatedecision.VerdictAcceptProposal,
		delegatedecision.VerdictNotNow, delegatedecision.VerdictClose:
		return true
	}
	return false
}

// liftDelegatedParkLabels takes the delegatedParkLabels still on a PR off
// once the delegate has resolved it (hivecommons/hive#15096 N13: the
// decision landed, `needs-human` stayed, the label-derived pass re-parked
// the row in 085 and the popover re-asked). Returns the labels removed; a
// failed removal is logged, not returned — the decision record stands and
// the tracker projection ranks it above the stale label.
//
// The lift runs last, after the decision's own writes, so the caller's
// context (the request, or the bounded post-approval reporting window) is
// often spent by then; hivecommons/hive#19256 saw every lift fail with
// `context deadline exceeded` and the row re-park in 085. It therefore runs
// on its own bounded context detached from the caller's cancellation.
func (s *Server) liftDelegatedParkLabels(ctx context.Context, in delegatedecision.Input, d delegatedecision.Decision) []string {
	if in.Kind != delegatedecision.KindPR || !delegatedDecisionResolves(d.Verdict) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), delegatedParkLiftTimeout)
	defer cancel()
	var lifted []string
	for _, label := range delegatedParkLabels {
		if !slices.ContainsFunc(in.Labels, func(l string) bool { return strings.EqualFold(l, label) }) {
			continue
		}
		if err := delegatedRemoveLabel(ctx, s.deps.GHClient, in.Repo, in.Number, label); err != nil {
			if s.deps.Logger != nil {
				s.deps.Logger.Warn("delegated decision: park label not lifted", "repo", in.Repo, "pr", in.Number, "label", label, "error", err)
			}
			continue
		}
		lifted = append(lifted, label)
	}
	return lifted
}

// delegatedRemoveLabel is the one label-removal write of the delegate: a
// solicited write (the operator chose Let hive decide), shared by the
// decision's own label actions and the park-label lift.
func delegatedRemoveLabel(ctx context.Context, client *ghpkg.Client, repo string, number int, label string) error {
	return client.RemoveLabel(ctx, repo, number, label)
}

// delegatedConfirmTargetUnchanged re-reads the pull request whose hand-off
// confirmation is about to write its label transition and reports whether it
// is still the one the decision validated: the approval's own head, author
// and body-digest check runs only after the transition, so without this read
// a target that moved between the gather and the click would lose its
// reviewer-handoff label and never see the transition retried
// (hivecommons/hive#28783).
func delegatedConfirmTargetUnchanged(ctx context.Context, client *ghpkg.Client, in delegatedecision.Input) error {
	owner, name, ok := strings.Cut(in.Repo, "/")
	if client == nil || !ok || owner == "" || name == "" || in.Number <= 0 {
		return errors.New("the hand-off confirmation has no pull request to re-read")
	}
	ctx, cancel := context.WithTimeout(ctx, adjudicationReadTimeout)
	defer cancel()
	pr, _, err := client.GoGitHub().PullRequests.Get(ctx, owner, name, in.Number)
	if err != nil {
		return fmt.Errorf("re-reading %s#%d before the hand-off confirmation: %w", in.Repo, in.Number, err)
	}
	if strings.EqualFold(pr.GetState(), "closed") {
		return fmt.Errorf("the hand-off confirmation found %s#%d closed; nothing was written", in.Repo, in.Number)
	}
	head := ""
	if pr.GetHead() != nil {
		head = strings.TrimSpace(pr.GetHead().GetSHA())
	}
	if head != strings.TrimSpace(in.HeadSHA) ||
		!strings.EqualFold(strings.TrimSpace(pr.GetUser().GetLogin()), strings.TrimSpace(in.Author)) ||
		review.PullRequestBodyDigest(pr.GetTitle(), pr.GetBody()) != review.PullRequestBodyDigest(in.Title, in.Body) {
		return errors.New("approval target changed since the decision; the hand-off label transition was not written — decide again")
	}
	return nil
}

// applyDelegatedLabelActions applies one label action of a delegated
// decision and returns its note: the write the actions loop performs,
// shared with the hand-off confirmation, which applies its label
// transition before the approval lifts needs-human
// (releaseHiveNeedsHumanOnPR's failure ordering, hivecommons/hive#28783).
func applyDelegatedLabelActions(ctx context.Context, client *ghpkg.Client, repoFull string, number int, a delegatedecision.Action) (string, error) {
	switch a.Kind {
	case delegatedecision.ActionLabelsAdd:
		for _, l := range a.Labels {
			color, desc := delegatedLabelMeta(l)
			if err := client.EnsureIssueLabel(ctx, repoFull, l, color, desc); err != nil {
				return "", fmt.Errorf("ensuring label %s: %w", l, err)
			}
		}
		if err := client.AddLabels(ctx, repoFull, number, a.Labels); err != nil {
			return "", fmt.Errorf("adding labels: %w", err)
		}
		return "labels added: " + strings.Join(a.Labels, ", "), nil
	case delegatedecision.ActionLabelsRemove:
		for _, l := range a.Labels {
			if err := delegatedRemoveLabel(ctx, client, repoFull, number, l); err != nil {
				return "", fmt.Errorf("removing label %s: %w", l, err)
			}
		}
		return "labels removed: " + strings.Join(a.Labels, ", "), nil
	default:
		// Unknown kinds write nothing: a new action kind reaching this
		// shared helper must be wired deliberately, not silently perform
		// the removal the default used to.
		return "", fmt.Errorf("unknown label action %q", a.Kind)
	}
}

func delegatedLabelMeta(label string) (color, description string) {
	switch strings.ToLower(label) {
	case delegatedecision.LabelNeedsOwner:
		return delegatedLabelColorNeedsOwner, "Only the hive owner can act on this (secrets, tokens, org permissions)"
	case delegatedecision.LabelFlakyTest:
		return delegatedLabelColorFlaky, "Quarantined flaky test: retried, deflake task filed"
	case delegatedecision.LabelTriageAccepted:
		return delegatedLabelColorTriage, "Triage accepted by a maintainer"
	}
	return "", ""
}

// delegatedDCOMissing reports whether the delegated decider must treat
// the PR's sign-off as owed: the park reason names DCO, or the stage
// store's cached commit check for this exact head counts an unsigned
// commit or a commit signed by neither its own author nor the PR author,
// which the contributor lane's DCO gate refuses as contributor-lane:no_dco
// whatever the row is parked for (hivecommons/hive#25730).
func delegatedDCOMissing(reason string, rec stagelabels.Record, recOK bool, head string) bool {
	if strings.Contains(strings.ToLower(reason), "dco") {
		return true
	}
	head = strings.TrimSpace(head)
	if !recOK || head == "" {
		return false
	}
	if _, unsigned, ok := rec.DCOFor(head); ok && unsigned > 0 {
		return true
	}
	if _, mismatched, ok := rec.DCOSignoffFor(head); ok && mismatched > 0 {
		return true
	}
	return false
}
