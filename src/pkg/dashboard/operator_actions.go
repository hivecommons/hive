package dashboard

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Operator action ledger (hivecommons/hive: "I need a way to see if I
// selected an action on an item so I can keep track of whether or not I
// addressed it"). Every owner row action the activity monitor submits —
// approve, give-direction, close-superseded, wontfix, let-hive-decide,
// hold / release, accept-triage, mark-needs-human — is appended here on the
// server, keyed by repo#number, so the ✓ badge survives reloads and shows in
// every browser. The record is written by wrapping the existing endpoints
// (recordOperatorAction): it never changes what they do, only remembers
// that they were asked and what they answered. The stage tracker derives
// the row's `last_operator_action` from it (stageTrackerOperatorAction),
// and GET /api/repos/{owner}/{repo}/items/{number} lists the whole history.

const (
	// Canonical action names (the dashboard's menu ids map onto these).
	operatorActionApprove         = "approve"
	operatorActionGiveDirection   = "give-direction"
	operatorActionCloseSuperseded = "close-superseded"
	operatorActionWontFix         = "wontfix"
	operatorActionCloseRead       = "close-read"
	operatorActionCloseIssue      = "close-issue"
	// operatorActionReleaseFiledForHelp is "Let <filer> work on this": the
	// filed-for-help marker dropped from the issue (hivecommons/hive#24141).
	operatorActionReleaseFiledForHelp = "release-filed-for-help"
	// operatorActionGiveBackToAgents is the churn row's hand-back: the
	// churn-triaged label applied so the hive offers the issue again
	// (hivecommons/hive#26501).
	operatorActionGiveBackToAgents = "give-back-to-agents"
	operatorActionOwnerWillDo      = "owner-will-do"
	operatorActionLetHiveDecide    = "let-hive-decide"
	operatorActionHold             = "hold"
	operatorActionRelease          = "release"
	operatorActionAcceptTriage     = "accept-triage"
	operatorActionMarkNeedsHuman   = "mark-needs-human"
	// operatorActionConfirmSentinel is the human-gate pill's "Confirm safe"
	// on a sentinel alert: the confirmation comment and the label removal.
	operatorActionConfirmSentinel = "confirm-sentinel"
	// Merge-gate answers on a 090 Ready-for-human-merge PR
	// (hivecommons/hive#15078): merged by the operator through the hive's
	// App, or queued for the hive's merge sweep.
	operatorActionMergeNow   = "merge-now"
	operatorActionQueueMerge = "queue-merge"
	// operatorActionAllowCI: held workflow runs approved by a person.
	operatorActionAllowCI = "allow-ci"
	// The operator's explicit re-authoring of a head that cannot merge
	// as-is (hivecommons/hive#15136).
	operatorActionReauthor = "re-author"
	// operatorActionAdopt / AdoptNow / Reroute are the 072 takeover
	// decisions (hivecommons/hive#15038): adopt-now is adopt with force.
	operatorActionAdopt    = "adopt"
	operatorActionAdoptNow = "adopt-now"
	operatorActionReroute  = "reroute"
	// operatorActionReleaseQueue is the takeover-free alternative
	// (hivecommons/hive#25040): the item joins the unclaimed fix queue.
	operatorActionReleaseQueue = "release-queue"
	// Watch / Unwatch are the operator-notice follows (hivecommons/hive#25216):
	// the per-viewer watch list behind /api/pr-follow.
	operatorActionWatch   = "watch"
	operatorActionUnwatch = "unwatch"

	// Stored outcomes: what the endpoint answered when the action was
	// submitted. `pending` is a delegated decision still running; the job's
	// end settles it (settleOperatorAction).
	operatorActionOutcomePending = "pending"
	operatorActionOutcomeApplied = "applied"
	operatorActionOutcomeNoOp    = "no-op"
	operatorActionOutcomeFailed  = "failed"
	// `executing`: the delegated decision is recorded and handed to a
	// worker (today: adopt-supersede → the adoption engine's next stage
	// pass). It is not `applied`: the ledger reports "done" only once the
	// worker's outcome is on the stage record — "adopted as #N" — or it
	// definitively failed (hivecommons/hive#15188). Detail carries the
	// verdict the worker is executing.
	operatorActionOutcomeExecuting = "executing"
	// `no-effect`: the dedup path found the earlier decision and judged
	// that it never took effect; Detail is the plain-words why.
	operatorActionOutcomeNoEffect = "no-effect"
	// `blocked`: the decision cannot take effect for a capability the hive
	// lacks (the GitHub App has no `workflows` permission); Detail says so
	// and the derived view names the blocker (hivecommons/hive#15099).
	operatorActionOutcomeBlocked = "blocked"
	// Derived only: a failed / no-op action whose item moved stage anyway.
	operatorActionOutcomeSuperseded = "superseded-by-state-change"

	// Derived row states (StageTrackerOperatorAction.State).
	operatorActionStateWaiting   = "waiting"
	operatorActionStateAddressed = "addressed"
	operatorActionStateStuck     = "stuck"
	operatorActionStateFailed    = "failed"
	operatorActionStatePending   = "pending"
	// executing: a worker is carrying the decision out; blocked: it cannot
	// be carried out until a person closes a capability gap.
	operatorActionStateExecuting = "executing"
	operatorActionStateBlocked   = "blocked"

	// operatorActionBlockerWorkflows is the blocker slug for an adoption
	// the workflow fence refused because the head edits a fenced file — a
	// hold the hive cannot clear itself. It keeps the capability-blocker
	// model's kind name (hivecommons/hive#15134), so the two compose.
	operatorActionBlockerWorkflows = "capability:workflows-permission"

	operatorActionsMaxPerItem       = 20
	operatorActionNoteMax           = 280
	operatorActionBodyMax           = 64 << 10
	operatorActionStuckAfterDefault = 30 * time.Minute
	// HIVE_OPERATOR_ACTION_STUCK_AFTER (Go duration) overrides how long a
	// recorded action may sit at the same stage before the badge turns amber.
	operatorActionStuckAfterEnv = "HIVE_OPERATOR_ACTION_STUCK_AFTER"
	// operatorActionClosedDetail is the /decision status word a close
	// answers with; an item whose newest action applied it leaves the
	// tracker at once (stageTrackerDropOperatorClosed).
	operatorActionClosedDetail       = "closed"
	operatorActionClosedGraceDefault = 15 * time.Minute
	// HIVE_OPERATOR_CLOSED_GRACE (Go duration) overrides how long a row the
	// operator closed from the dashboard is kept off the tracker while
	// GitHub's list catches up.
	operatorActionClosedGraceEnv = "HIVE_OPERATOR_CLOSED_GRACE"
)

// operatorActionsPath is where the ledger persists; tests point it at a
// temp file (or "" for memory only).
var operatorActionsPath = "/data/operator-actions.json"

// OperatorAction is one recorded row action.
type OperatorAction struct {
	Action string `json:"action"`
	Actor  string `json:"actor"`
	// ActorKind is the producer label for this record: actorKindHuman, because
	// only the dashboard wrapper around an authenticated person's request
	// writes the ledger. A record persisted before this field existed loads
	// with "" (unknown) and is not retroactively called human (actor_kind.go).
	ActorKind string    `json:"actor_kind,omitempty"`
	At        time.Time `json:"at"`
	// Note is the comment / direction / reason the operator typed
	// (truncated); Target names what the action pointed at (the superseding
	// PR of a close-superseded).
	Note    string `json:"note,omitempty"`
	Target  string `json:"target,omitempty"`
	Outcome string `json:"outcome"`
	// Detail is the endpoint's status word (unparked, approval-commented,
	// closed, …), the delegated verdict, or the error on a failure.
	Detail  string `json:"detail,omitempty"`
	HeadSHA string `json:"head_sha,omitempty"`
	// Stage is the item's stage number when the action was recorded (0 when
	// unknown), so the tracker can tell "still at 085" from "moved on".
	Stage int `json:"stage,omitempty"`
	// Verdict / Rule are the delegate's structured answer on a settled
	// let-hive-decide (delegatedecision.Verdict and rule slug), so the
	// tracker can project the decision's effect onto the row without
	// parsing Detail (hivecommons/hive#15126).
	Verdict string `json:"verdict,omitempty"`
	Rule    string `json:"rule,omitempty"`
	// Ask is what a decision that kept the park left for a person to confirm
	// or do, so the history can name it.
	Ask string `json:"ask,omitempty"`
	// JobID is the let-hive-decide job this record is for (the `id` the
	// endpoint answered with), so the job's status can still be read back
	// from the ledger once the in-memory job is gone: evicted after
	// delegatedDecisionJobTTL, or lost with the process that ran it.
	JobID string `json:"job_id,omitempty"`
}

type operatorActionStore struct {
	mu     sync.Mutex
	path   string
	loaded bool
	items  map[string][]OperatorAction
}

func newOperatorActionStore(path string) *operatorActionStore {
	return &operatorActionStore{path: path, items: map[string][]OperatorAction{}}
}

func operatorActionKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

func (st *operatorActionStore) load() {
	if st.loaded {
		return
	}
	st.loaded = true
	if st.path == "" {
		return
	}
	data, err := os.ReadFile(st.path)
	if err != nil {
		return
	}
	var items map[string][]OperatorAction
	if json.Unmarshal(data, &items) == nil && items != nil {
		st.items = items
	}
}

func (st *operatorActionStore) persist() error {
	if st.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st.items, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

// Record appends one action for repo#number, keeping the newest
// operatorActionsMaxPerItem.
func (st *operatorActionStore) Record(repo string, number int, a OperatorAction) error {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	key := operatorActionKey(repo, number)
	list := append(st.items[key], a)
	if len(list) > operatorActionsMaxPerItem {
		list = list[len(list)-operatorActionsMaxPerItem:]
	}
	st.items[key] = list
	return st.persist()
}

// Settle updates the newest pending record of `action` on repo#number
// (a delegated decision whose job just ended). Returns false when there is
// none.
func (st *operatorActionStore) Settle(repo string, number int, action, outcome, detail string) (bool, error) {
	return st.SettleDecision(repo, number, action, outcome, detail, "", "")
}

// SettleDecision is Settle with the delegate's structured verdict and
// rule kept on the record.
func (st *operatorActionStore) SettleDecision(repo string, number int, action, outcome, detail, verdict, rule string, appliedHead ...string) (bool, error) {
	head := ""
	if len(appliedHead) > 0 {
		head = appliedHead[0]
	}
	return st.settleDecision(repo, number, action, outcome, detail, verdict, rule, "", head)
}

// settleDecision is SettleDecision with what the decision left to a person.
func (st *operatorActionStore) settleDecision(repo string, number int, action, outcome, detail, verdict, rule, ask, appliedHead string) (bool, error) {
	if st == nil {
		return false, nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	list := st.items[operatorActionKey(repo, number)]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Action == action && list[i].Outcome == operatorActionOutcomePending {
			list[i].Outcome = outcome
			list[i].Detail = detail
			list[i].Verdict = verdict
			list[i].Rule = rule
			list[i].Ask = ask
			if appliedHead != "" {
				list[i].HeadSHA = appliedHead
			}
			return true, st.persist()
		}
	}
	return false, nil
}

// operatorActionRestartInterrupted is one record InterruptPendingAfterRestart
// settled: the item it was on, and the record as it was before.
type operatorActionRestartInterrupted struct {
	Repo   string
	Number int
	Record OperatorAction
}

// InterruptPendingAfterRestart settles, as failed with detail, every record
// of action still pending when this process opened the ledger, and returns
// what it changed. It must run before this process records anything: a
// record still pending then was left by a process that ended before its job
// did, and no job of this process will ever settle it.
func (st *operatorActionStore) InterruptPendingAfterRestart(action, detail string) ([]operatorActionRestartInterrupted, error) {
	if st == nil {
		return nil, nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	var out []operatorActionRestartInterrupted
	for key, list := range st.items {
		for i := range list {
			if list[i].Action != action || list[i].Outcome != operatorActionOutcomePending {
				continue
			}
			it := operatorActionRestartInterrupted{Record: list[i]}
			if cut := strings.LastIndex(key, "#"); cut > 0 {
				it.Repo = key[:cut]
				it.Number, _ = strconv.Atoi(key[cut+1:])
			}
			list[i].Outcome = operatorActionOutcomeFailed
			list[i].Detail = detail
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	slices.SortFunc(out, func(a, b operatorActionRestartInterrupted) int {
		if c := strings.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		return a.Number - b.Number
	})
	return out, st.persist()
}

// List returns a copy of the actions recorded for repo#number, oldest first.
func (st *operatorActionStore) List(repo string, number int) []OperatorAction {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	return slices.Clone(st.items[operatorActionKey(repo, number)])
}

// Keys returns every repo#number with at least one record.
func (st *operatorActionStore) Keys() []string {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.load()
	out := make([]string, 0, len(st.items))
	for k, v := range st.items {
		if len(v) > 0 {
			out = append(out, k)
		}
	}
	return out
}

// operatorActions is the server's ledger, opened on first use.
func (s *Server) operatorActions() *operatorActionStore {
	if s == nil {
		return nil
	}
	s.operatorActionsOnce.Do(func() {
		if s.operatorActionStore == nil {
			s.operatorActionStore = newOperatorActionStore(operatorActionsPath)
		}
		// Before this process records anything: a let-hive-decide still
		// pending was started by a previous process (a restart or upgrade
		// ended it mid-job) and would otherwise read "pending" forever.
		s.settleDelegatedInterruptedByRestart(s.operatorActionStore)
	})
	return s.operatorActionStore
}

// operatorActionStuckAfter is how long a recorded action may sit at the
// same stage before the row's badge turns amber.
func operatorActionStuckAfter() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(operatorActionStuckAfterEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return operatorActionStuckAfterDefault
}

// operatorActionRequest is the request-side shape of a recorded action:
// which canonical name it takes and what the operator attached to it.
type operatorActionRequest struct {
	Action string
	Note   string
	Target string
	Head   string
	// Repo and Number name the item for a route that carries neither in its
	// path (/api/pr-follow). They are empty/zero for the item routes, whose
	// path values win.
	Repo   string
	Number int
}

// operatorActionFromBody maps one endpoint's request body onto a canonical
// action. endpoint is the route's last path segment. ok=false means the
// request names no recordable action (an unknown decision verb, say).
func operatorActionFromBody(endpoint string, body []byte) (operatorActionRequest, bool) {
	var raw struct {
		Decision     string `json:"decision"`
		Comment      string `json:"comment"`
		SupersededBy string `json:"superseded_by"`
		Held         *bool  `json:"held"`
		Reason       string `json:"reason"`
		Head         string `json:"head"`
		Force        bool   `json:"force"`
		To           string `json:"to"`
		Issue        int    `json:"issue"`
		// Chosen is the preview button the operator pressed ("Let hive do
		// that · previewed adopt-supersede"), hivecommons/hive#15126.
		Chosen string `json:"chosen"`
		// Repo / Number / Watching carry the PR a follow route names in its
		// body rather than its path (hivecommons/hive#25216).
		Repo     string `json:"repo"`
		Number   int    `json:"number"`
		PR       string `json:"pr"`
		Watching *bool  `json:"watching"`
	}
	if len(bytes.TrimSpace(body)) > 0 {
		_ = json.Unmarshal(body, &raw)
	}
	out := operatorActionRequest{Head: strings.TrimSpace(raw.Head)}
	switch endpoint {
	case "decision":
		switch strings.ToLower(strings.TrimSpace(raw.Decision)) {
		case repoItemDecisionApprove:
			out.Action = operatorActionApprove
		case repoItemDecisionDirection:
			out.Action = operatorActionGiveDirection
		case repoItemDecisionCloseSuperseded:
			out.Action = operatorActionCloseSuperseded
			out.Target = strings.TrimSpace(raw.SupersededBy)
		case repoItemDecisionCloseWontFix:
			out.Action = operatorActionWontFix
		case repoItemDecisionCloseRead:
			out.Action = operatorActionCloseRead
		case repoItemDecisionCloseIssue:
			out.Action = operatorActionCloseIssue
		case repoItemDecisionReleaseFiledForHelp:
			out.Action = operatorActionReleaseFiledForHelp
			if raw.Issue > 0 {
				out.Target = "#" + strconv.Itoa(raw.Issue)
			}
		case repoItemDecisionGiveBackToAgents:
			out.Action = operatorActionGiveBackToAgents
		case repoItemDecisionOwnerWillDo:
			out.Action = operatorActionOwnerWillDo
		case repoItemDecisionMergeNow:
			out.Action = operatorActionMergeNow
		case repoItemDecisionAllowCI:
			out.Action = operatorActionAllowCI
		case repoItemDecisionQueueMerge:
			out.Action = operatorActionQueueMerge
		case repoItemDecisionReauthor:
			out.Action = operatorActionReauthor
		case repoItemDecisionAdopt:
			out.Action = operatorActionAdopt
			if raw.Force {
				out.Action = operatorActionAdoptNow
			}
		case repoItemDecisionReroute:
			out.Action = operatorActionReroute
			out.Target = strings.TrimPrefix(strings.TrimSpace(raw.To), "@")
		case repoItemDecisionReleaseQueue:
			out.Action = operatorActionReleaseQueue
		default:
			return out, false
		}
		out.Note = truncateOperatorNote(raw.Comment)
		if out.Note == "" {
			out.Note = truncateOperatorNote(raw.Chosen)
		}
	case "decide-delegated":
		out.Action = operatorActionLetHiveDecide
		out.Note = truncateOperatorNote(raw.Chosen)
	case "hold":
		if raw.Held == nil {
			return out, false
		}
		out.Action = operatorActionRelease
		if *raw.Held {
			out.Action = operatorActionHold
		}
	case "accept-triage":
		out.Action = operatorActionAcceptTriage
	case "send-to-human":
		out.Action = operatorActionMarkNeedsHuman
		out.Note = truncateOperatorNote(raw.Reason)
	case "sentinel-confirm":
		out.Action = operatorActionConfirmSentinel
		out.Note = truncateOperatorNote(raw.Comment)
	case "pr-follow":
		if raw.Watching == nil {
			return out, false
		}
		out.Action = operatorActionUnwatch
		if *raw.Watching {
			out.Action = operatorActionWatch
		}
		out.Repo = strings.TrimSpace(raw.Repo)
		out.Number = raw.Number
		// The route also accepts the canonical "repo#number" key; the ledger
		// needs the parts, so split it here exactly as the handler does.
		if pr := strings.TrimSpace(raw.PR); pr != "" {
			if hash := strings.LastIndex(pr, "#"); hash > 0 && hash < len(pr)-1 {
				out.Repo = pr[:hash]
				if n, err := strconv.Atoi(pr[hash+1:]); err == nil {
					out.Number = n
				}
			}
		}
	default:
		return out, false
	}
	return out, true
}

// operatorActionJobID reads the job id out of a decide-delegated answer
// (the job snapshot); "" when there is none.
func operatorActionJobID(body []byte) string {
	var resp struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &resp) != nil {
		return ""
	}
	return strings.TrimSpace(resp.ID)
}

func truncateOperatorNote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > operatorActionNoteMax {
		return s[:operatorActionNoteMax-1] + "…"
	}
	return s
}

// operatorActionOutcome reads the endpoint's answer: HTTP status plus the
// JSON it wrote. record=false means the request never became an action
// (rejected before anything was asked of GitHub: bad body, no permission,
// unknown item).
func operatorActionOutcome(status int, body []byte) (outcome, detail, head string, record bool) {
	var resp map[string]any
	if len(bytes.TrimSpace(body)) > 0 {
		_ = json.Unmarshal(body, &resp)
	}
	str := func(k string) string {
		v, _ := resp[k].(string)
		return strings.TrimSpace(v)
	}
	head = str("head")
	switch {
	case status == http.StatusAccepted:
		return operatorActionOutcomePending, str("status"), head, true
	case status >= 200 && status < 300:
		if already, _ := resp["alreadyAccepted"].(bool); already {
			return operatorActionOutcomeNoOp, "already accepted", head, true
		}
		detail = str("status")
		// A 200 that refused the action (a paused repo, an unreachable
		// head) is a failure on the ledger, with the result's one-line why
		// as the detail (hivecommons/hive#15436).
		if detail == rowActionRefused || detail == approvalIncompleteStatus {
			if res, ok := resp["result"].(map[string]any); ok {
				if why, _ := res["outcome"].(string); strings.TrimSpace(why) != "" {
					detail = strings.TrimSpace(why)
				}
			}
			return operatorActionOutcomeFailed, detail, head, true
		}
		if detail == "" {
			if released, ok := resp["released"].([]any); ok && len(released) > 0 {
				parts := make([]string, 0, len(released))
				for _, r := range released {
					if s, ok := r.(string); ok {
						parts = append(parts, s)
					}
				}
				detail = strings.Join(parts, ", ")
			}
		}
		if res, ok := resp["result"].(map[string]any); ok {
			if action, _ := res["action"].(string); action == rowActionNoop {
				verdict := ""
				if d, ok := resp["decision"].(map[string]any); ok {
					verdict, _ = d["verdict"].(string)
				}
				var rr RowActionResult
				if raw, err := json.Marshal(res); err == nil {
					_ = json.Unmarshal(raw, &rr)
				}
				return operatorActionOutcomeNoOp, operatorActionNoopDetail(verdict, &rr), head, true
			}
		}
		if d, ok := resp["decision"].(map[string]any); ok && status == http.StatusOK {
			if st, _ := resp["status"].(string); st == delegatedJobStatusFailed {
				return operatorActionOutcomeFailed, str("error"), head, true
			}
			if v, _ := d["verdict"].(string); v != "" {
				rule, _ := d["rule"].(string)
				if o, dd, ok := delegatedVerdictOutcome(v, rule); ok {
					return o, dd, head, true
				}
				detail = delegatedDecidedDetail(v, rule)
			}
		}
		return operatorActionOutcomeApplied, detail, head, true
	case status == http.StatusConflict:
		return operatorActionOutcomeNoOp, str("error"), head, true
	case status >= 500:
		return operatorActionOutcomeFailed, str("error"), head, true
	default:
		return "", "", head, false
	}
}

// operatorActionWriter captures what an item-action handler answers so the
// ledger can record it after the fact.
type operatorActionWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	// afterRecord starts delegated work only after the pending row is written.
	afterRecord func()
}

func (w *operatorActionWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *operatorActionWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.body.Len() < operatorActionBodyMax {
		w.body.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *operatorActionWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// recordOperatorAction wraps an item-action handler so the action it
// performs lands in the ledger with the outcome the handler answered. The
// handler itself is untouched: the body is re-supplied to it and the
// response passes straight through.
func (s *Server) recordOperatorAction(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, operatorActionBodyMax))
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		endpoint := segs[len(segs)-1]
		req, known := operatorActionFromBody(endpoint, body)
		cw := &operatorActionWriter{ResponseWriter: w}
		defer func() {
			if cw.afterRecord != nil {
				cw.afterRecord()
			}
		}()
		h(cw, r)
		if !known {
			return
		}
		outcome, detail, head, record := operatorActionOutcome(cw.status, cw.body.Bytes())
		if !record {
			return
		}
		owner, repoName := r.PathValue("owner"), r.PathValue("repo")
		number, err := strconv.Atoi(r.PathValue("number"))
		if owner == "" || repoName == "" || err != nil || number <= 0 {
			// A route whose target travels in the body instead of the path
			// (/api/pr-follow, #25216): fall back to the parsed request. A
			// bare repo is qualified with the hive's project.org.
			if req.Repo == "" || req.Number <= 0 {
				return
			}
			owner, repoName = splitOperatorActionRepo(req.Repo)
			if owner == "" && s.deps != nil && s.deps.Config != nil {
				owner = strings.TrimSpace(s.deps.Config.Project.Org)
			}
			number = req.Number
			if owner == "" || repoName == "" {
				return
			}
		}
		repoFull := owner + "/" + repoName
		if head == "" {
			head = req.Head
		}
		a := OperatorAction{
			Action: req.Action, Actor: requestUser(r), ActorKind: actorKindHuman, At: time.Now().UTC(),
			Note: req.Note, Target: req.Target, Outcome: outcome, Detail: detail, HeadSHA: head,
		}
		if req.Action == operatorActionLetHiveDecide && (cw.status == http.StatusAccepted || cw.status == http.StatusOK) {
			// Only a request that started the job names it: a 409 answers
			// with the job some other request is running.
			a.JobID = operatorActionJobID(cw.body.Bytes())
		}
		if rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number)); ok {
			a.Stage = rec.Stage.Number()
		}
		if err := s.operatorActions().Record(repoFull, number, a); err != nil && s.logger != nil {
			s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
		}
		s.adjudicatorNoteDecision(repoFull, number, a)
		// The feed classifies from the rows the tracker cache already
		// holds and never rebuilds it (standingRulesCachedRow), so the
		// decide request pays no tracker rebuild and the row is the
		// snapshot the person decided on. It does read the forge for a pull
		// request's author and changed files, bounded by
		// standingRulesFactsTimeout (standing_rules.go, hivecommons/hive#28824).
		s.noteStandingRuleDecision(repoFull, number, req.Action, a.Actor, outcome)
		s.invalidateStageTrackerCache()
	}
}

// splitOperatorActionRepo splits an "owner/repo" body value into its parts;
// a bare name is returned as the repo with an empty owner.
func splitOperatorActionRepo(repo string) (owner, name string) {
	repo = strings.TrimSpace(repo)
	if i := strings.LastIndex(repo, "/"); i > 0 && i < len(repo)-1 {
		return repo[:i], repo[i+1:]
	}
	return "", repo
}

// settleOperatorAction closes the pending let-hive-decide record once the
// delegated job ends.
func (s *Server) settleOperatorAction(repoFull string, number int, job *delegatedDecisionJob) {
	if s == nil || job == nil {
		return
	}
	outcome, detail := settledDelegatedOutcome(job)
	verdict, rule := "", ""
	if job.Decision != nil {
		verdict, rule = string(job.Decision.Verdict), job.Decision.Rule
	}
	ask := ""
	if job.Decision != nil && delegatedecision.LeavesToOwner(*job.Decision) {
		ask = truncateOperatorNote(askpolicy.PlainLogins(delegatedecision.OwnerStep(*job.Decision)))
	}
	if _, err := s.operatorActions().settleDecision(repoFull, number, operatorActionLetHiveDecide, outcome, detail, verdict, rule, ask, job.ApprovalHeadSHA); err != nil && s.logger != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	s.invalidateStageTrackerCache()
}

// settledDelegatedOutcome maps a finished delegated job onto the ledger's
// outcome word and detail. The order matters: a failed job wins; a dedup
// no-op / no-effect result wins over the verdict; an adopt-supersede that
// executed is `executing`, because adding the request label is not the
// adoption (hivecommons/hive#15188); a capability-gap recommendation is
// `blocked`; everything else is `applied`.
func settledDelegatedOutcome(job *delegatedDecisionJob) (outcome, detail string) {
	outcome, detail = operatorActionOutcomeApplied, ""
	verdict, rule := "", ""
	// An early-stage answer is its own sentence: the row shows it.
	if job.Status != delegatedJobStatusFailed && job.Decision != nil && delegatedecision.IsEarlyStageRule(job.Decision.Rule) {
		return operatorActionOutcomeApplied, job.Decision.Text
	}
	if job.Decision != nil {
		verdict, rule = string(job.Decision.Verdict), job.Decision.Rule
		detail = delegatedDecidedDetail(verdict, rule)
		if job.Decision.KeepsPark {
			detail += " — kept for the owner"
		}
	}
	switch {
	case job.Status == delegatedJobStatusFailed:
		return operatorActionOutcomeFailed, job.Error
	case job.Result != nil && job.Result.Action == rowActionNoEffect:
		return operatorActionOutcomeNoEffect, operatorActionNoEffectDetail(job.Result)
	case job.Result != nil && job.Result.Action == rowActionNoop:
		return operatorActionOutcomeNoOp, operatorActionNoopDetail(verdict, job.Result)
	}
	if o, d, ok := delegatedVerdictOutcome(verdict, rule); ok {
		return o, d
	}
	return outcome, detail
}

// delegatedDecidedDetail is the ✓ hover's "hive decided: …" sentence: the
// human-merge rules spell their path, every other rule is named in brackets.
func delegatedDecidedDetail(verdict, rule string) string {
	if p := delegatedHumanMergeDecidedPath(rule); p != "" {
		return "hive decided: " + p
	}
	detail := "hive decided: " + verdict
	if rule != "" {
		detail += " (" + rule + ")"
	}
	return detail
}

// delegatedVerdictOutcome is shared by the synchronous response path and
// the async settle: a capability-gap recommendation is `blocked`; an
// adopt-supersede is `executing` until the adoption engine records a copy
// or a refusal (hivecommons/hive#15188). ok is false for every other verdict.
func delegatedVerdictOutcome(verdict, rule string) (outcome, detail string, ok bool) {
	switch {
	case rule == delegatedecision.RuleCapabilityGap:
		return operatorActionOutcomeBlocked, "decided: " + verdict + " (" + rule + ") — " + delegatedecision.Plain(delegatedecision.GlossaryWorkflowPath), true
	case verdict == string(delegatedecision.VerdictAdoptSupersede):
		if p := delegatedHumanMergeDecidedPath(rule); p != "" {
			return operatorActionOutcomeExecuting, "hive decided: " + p, true
		}
		return operatorActionOutcomeExecuting, "decided: " + verdict + " (" + rule + ") · executing…", true
	}
	return "", "", false
}

// operatorActionNoEffectDetail is the dedup path's own sentence ("Hive
// decided … but it hasn't taken effect: <why>"), minus the leading verb.
func operatorActionNoEffectDetail(res *RowActionResult) string {
	if res == nil {
		return "the earlier decision has not taken effect"
	}
	out := strings.TrimSpace(res.Outcome)
	if out == "" {
		out = "the earlier decision has not taken effect"
		if res.Why != "" {
			out += ": " + delegatedecision.Plain(res.Why)
		}
	}
	return strings.TrimSuffix(out, ".")
}

// operatorActionNoopDetail spells a repeat decision out in plain words:
// what the hive had already decided, when, and what still blocks it.
func operatorActionNoopDetail(verdict string, res *RowActionResult) string {
	out := "the hive had already decided"
	if verdict != "" {
		out += " '" + verdict + "'"
	}
	if res != nil && res.AppliedAt != nil && !res.AppliedAt.IsZero() {
		out += " at " + res.AppliedAt.UTC().Format("15:04 UTC")
	}
	if res != nil {
		if b, ok := strings.CutPrefix(res.Next, "Still blocked by "); ok {
			out += " and it has not taken effect — still blocked: " + strings.TrimSuffix(b, ".")
		}
	}
	return out
}

// StageTrackerOperatorAction is the row-payload view of the newest recorded
// action: the record plus what the tracker can say about it now.
type StageTrackerOperatorAction struct {
	Action string `json:"action"`
	Actor  string `json:"actor"`
	// ActorKind is who produced the action: human for a dashboard action
	// recorded with the field, unknown ("") for a record written before it
	// existed (actor_kind.go).
	ActorKind string    `json:"actor_kind,omitempty"`
	At        time.Time `json:"at"`
	Note      string    `json:"note,omitempty"`
	Target    string    `json:"target,omitempty"`
	Outcome   string    `json:"outcome"`
	Detail    string    `json:"detail,omitempty"`
	HeadSHA   string    `json:"head_sha,omitempty"`
	// StageAt is the stage the item was on when the action was recorded.
	StageAt int `json:"stage_at,omitempty"`
	// Verdict / Rule are the delegate's structured answer on a settled
	// let-hive-decide (hivecommons/hive#15126).
	Verdict string `json:"verdict,omitempty"`
	Rule    string `json:"rule,omitempty"`
	// State is the at-a-glance verdict: addressed (the item moved on, or
	// the control the action asked for is in effect), waiting (same stage,
	// recently), stuck (same stage past the stuck window), pending (a
	// delegated decision still running) or failed.
	State string `json:"state"`
	// StuckAfterSeconds is the window `stuck` is judged against.
	StuckAfterSeconds int64 `json:"stuck_after_seconds,omitempty"`
	// Followed is what the hive did next: the stage hops recorded after the
	// action, oldest first (capped), so the row can tell the decision trail
	// — owner's choice, then the hive's moves — in order.
	Followed []StageTrackerHop `json:"followed,omitempty"`
	// Progress is, for an `executing` decision, what the worker has done
	// with it so far in plain words: "adopted as #N", "could not adopt:
	// …", or that it is still being carried out (hivecommons/hive#15188).
	Progress string `json:"progress,omitempty"`
	// Blocker names the capability gap holding the decision, as the
	// capability-blocker model spells it (capability:workflows-permission),
	// when State is blocked.
	Blocker string `json:"blocker,omitempty"`
	// Human is what, if anything, a person can do now — "" when nothing.
	Human string `json:"human,omitempty"`
	// ProgressAt is when the fact Progress reports happened, when that is
	// later than the action itself (a released item's run ending): the row
	// shows its one-line result from this time, not only from the click
	// (hivecommons/hive#26254).
	ProgressAt *time.Time `json:"progress_at,omitempty"`
}

// operatorActionExecution is what the stage record says about the worker
// side of an `executing` decision: the adoption engine's outcome for an
// adopt-supersede (hivecommons/hive#15188).
type operatorActionExecution struct {
	// AdoptedBy is the open hive copy (> 0 once the adoption ran).
	AdoptedBy int
	// AdoptedByState qualifies AdoptedBy (stageTrackerAdoptedByState).
	AdoptedByState string
	// Refused is the adoption engine's terminal refusal slug for this head
	// ("adoption-stalled:contributor-lane:workflow-path"), "" when none.
	Refused string
	// Superseded: the original was closed in favour of the copy.
	Superseded bool
}

// operatorActionExecutionFor reads the execution state off the tracker item
// and its stage record.
func operatorActionExecutionFor(it StageTrackerItem, rec stagelabels.Record, hasRec bool) operatorActionExecution {
	out := operatorActionExecution{AdoptedBy: it.AdoptedBy, AdoptedByState: it.AdoptedByState}
	if !hasRec {
		if strings.HasPrefix(it.Reason, stagelabels.LaneReasonAdoptionStalledPrefix) {
			out.Refused = it.Reason
		}
		return out
	}
	if rec.AdoptedBy > 0 {
		out.AdoptedBy, out.AdoptedByState = rec.AdoptedBy, stageTrackerAdoptedByState(rec)
	}
	out.Superseded = rec.Superseded()
	if rec.AdoptEscalatedReason != "" && (rec.AdoptEscalatedHead == "" || it.Head == "" || rec.AdoptEscalatedHead == it.Head) {
		out.Refused = rec.AdoptEscalatedReason
	} else if strings.HasPrefix(it.Reason, stagelabels.LaneReasonAdoptionStalledPrefix) {
		out.Refused = it.Reason
	}
	return out
}

// operatorActionExecutingView fills State / Progress / Blocker / Human for
// an `executing` adopt-supersede from the worker's recorded outcome.
func operatorActionExecutingView(out *StageTrackerOperatorAction, exec operatorActionExecution, sinceAction time.Duration, stuckAfter time.Duration) {
	switch {
	case exec.Refused != "" && strings.Contains(exec.Refused, stageengineprstage.ContributorLaneReasonWorkflowPath):
		out.State = operatorActionStateBlocked
		out.Blocker = operatorActionBlockerWorkflows
		out.Progress = "could not adopt: " + delegatedecision.Plain(delegatedecision.GlossaryWorkflowPath)
		out.Human = adoptWorkflowFenceNext
	case exec.Refused != "":
		out.State = operatorActionStateFailed
		out.Progress = "could not adopt: " + delegatedecision.Plain(exec.Refused)
		out.Human = "Re-run the decision once the cause is cleared, or act on GitHub."
	case exec.AdoptedBy > 0 && exec.AdoptedByState == stageTrackerAdoptedClosedTwice:
		out.State = operatorActionStateFailed
		out.Progress = "could not adopt: the hive's copies (last #" + strconv.Itoa(exec.AdoptedBy) + ") were closed without merging twice; the hive stopped opening copies"
		out.Human = "Reopen one of the copies, close this PR, or say what should happen."
	case exec.AdoptedBy > 0 && exec.AdoptedByState == stageTrackerAdoptedCopyFailed:
		out.State = operatorActionStateFailed
		out.Progress = "could not adopt: the hive's copy #" + strconv.Itoa(exec.AdoptedBy) + " could not be finished"
		out.Human = "Re-run the decision, or act on GitHub."
	case exec.AdoptedBy > 0 && exec.AdoptedByState == stageTrackerAdoptedClosed:
		out.State = operatorActionStateExecuting
		out.Progress = "the hive's copy #" + strconv.Itoa(exec.AdoptedBy) + " was closed without merging; the hive is opening a fresh one"
	case exec.AdoptedBy > 0:
		out.State = operatorActionStateAddressed
		out.Outcome = operatorActionOutcomeApplied
		out.Progress = "adopted as #" + strconv.Itoa(exec.AdoptedBy)
		if exec.Superseded {
			out.Progress += " — this PR is closed in its favour"
		} else {
			out.Progress += " — the hive's copy carries the work; this PR closes when it merges"
		}
	case sinceAction >= stuckAfter:
		out.State = operatorActionStateStuck
		out.Progress = "no adoption on record " + formatSinceWords(sinceAction) + " after the decision — " + delegatedecision.Plain(delegatedecision.GlossaryAdoptionUndone)
		out.Human = "Re-run the decision, or act on GitHub."
	default:
		out.State = operatorActionStateExecuting
		out.Progress = delegatedecision.Plain(delegatedecision.GlossaryAdoptionExecuting)
	}
}

// formatSinceWords renders a duration the way the badge does ("12 min",
// "2 h").
func formatSinceWords(d time.Duration) string {
	if d < time.Hour {
		return strconv.Itoa(int(d/time.Minute)) + " min"
	}
	return strconv.Itoa(int(d/time.Hour)) + " h"
}

const operatorActionFollowedMax = 5

// operatorActionFollowed picks the hops that came after the action.
func operatorActionFollowed(a OperatorAction, history []StageTrackerHop) []StageTrackerHop {
	var out []StageTrackerHop
	for _, h := range history {
		if !a.At.IsZero() && h.At.After(a.At) {
			out = append(out, h)
		}
	}
	if len(out) > operatorActionFollowedMax {
		out = out[len(out)-operatorActionFollowedMax:]
	}
	return out
}

// operatorActionAddressed says whether the item now shows what the action
// asked for: a hold / release / needs-human by its modifier, anything else
// by having left the stage it was recorded on (a close leaves the list).
func operatorActionAddressed(a OperatorAction, stage int, modifiers []string) bool {
	switch a.Action {
	case operatorActionHold:
		return slices.Contains(modifiers, modHold)
	case operatorActionRelease:
		return !slices.Contains(modifiers, modHold)
	case operatorActionMarkNeedsHuman:
		return slices.Contains(modifiers, modNeedsHuman)
	case operatorActionAcceptTriage:
		return !slices.Contains(modifiers, modNeedsTriage) && stage != stagelabels.TriageNeeded.Number()
	case operatorActionReleaseClaim:
		// A recorded release already happened; no stage change is owed.
		return true
	}
	return a.Stage != 0 && stage != a.Stage
}

// stageTrackerOperatorAction derives the row view of the newest record.
func stageTrackerOperatorAction(actions []OperatorAction, stage int, modifiers []string, history []StageTrackerHop, now time.Time, stuckAfter time.Duration) *StageTrackerOperatorAction {
	return stageTrackerOperatorActionExec(actions, stage, modifiers, history, now, stuckAfter, operatorActionExecution{})
}

// stageTrackerOperatorActionExec is stageTrackerOperatorAction with the
// worker-side execution state for an `executing` decision.
func stageTrackerOperatorActionExec(actions []OperatorAction, stage int, modifiers []string, history []StageTrackerHop, now time.Time, stuckAfter time.Duration, exec operatorActionExecution) *StageTrackerOperatorAction {
	return stageTrackerOperatorActionFull(actions, stage, modifiers, history, now, stuckAfter, exec, nil)
}

// stageTrackerOperatorActionFull is stageTrackerOperatorActionExec with what
// became of an applied "Release to the fix queue" (release is nil for every
// other action, and for a caller that has no queue to read).
func stageTrackerOperatorActionFull(actions []OperatorAction, stage int, modifiers []string, history []StageTrackerHop, now time.Time, stuckAfter time.Duration, exec operatorActionExecution, release *operatorActionReleaseFacts) *StageTrackerOperatorAction {
	if len(actions) == 0 {
		return nil
	}
	a := actions[len(actions)-1]
	out := &StageTrackerOperatorAction{
		Action: a.Action, Actor: a.Actor, ActorKind: a.ActorKind, At: a.At, Note: a.Note, Target: a.Target, Outcome: a.Outcome, Detail: a.Detail,
		HeadSHA: a.HeadSHA, StageAt: a.Stage, StuckAfterSeconds: int64(stuckAfter / time.Second),
		Verdict: a.Verdict, Rule: a.Rule,
		Followed: operatorActionFollowed(a, history),
	}
	if out.Verdict == "" {
		out.Verdict, out.Rule = operatorActionVerdictFromDetail(a.Detail)
	}
	addressed := operatorActionAddressed(a, stage, modifiers)
	switch {
	case a.Outcome == operatorActionOutcomePending:
		out.State = operatorActionStatePending
	case a.Outcome == operatorActionOutcomeExecuting:
		// The worker's record decides, not the stage: an adopted PR sits
		// at 074 or stays at 085 with its copy open; a refused one is back
		// at 085 — "left the stage" would misread both.
		var since time.Duration
		if !a.At.IsZero() {
			since = now.Sub(a.At)
		}
		operatorActionExecutingView(out, exec, since, stuckAfter)
	case a.Outcome == operatorActionOutcomeBlocked:
		out.State = operatorActionStateBlocked
		out.Blocker = operatorActionBlockerWorkflows
		out.Progress = "could not adopt: " + delegatedecision.Plain(delegatedecision.GlossaryWorkflowPath)
		out.Human = adoptWorkflowFenceNext
	case a.Outcome == operatorActionOutcomeNoEffect && !addressed:
		out.State = operatorActionStateStuck
		out.Progress = a.Detail
		out.Human = "Re-run the decision, or act on GitHub."
	case !addressed && release != nil && a.Action == operatorActionReleaseQueue && a.Outcome == operatorActionOutcomeApplied:
		// The queue and the release's own record decide, not the clock: a
		// released PR stays at its stage until somebody pushes, so "same
		// stage, recently" said nothing about whether anybody took it
		// (hivecommons/hive#26254).
		operatorActionReleaseView(out, *release, now, stuckAfter)
	case addressed:
		out.State = operatorActionStateAddressed
		if a.Outcome == operatorActionOutcomeFailed || a.Outcome == operatorActionOutcomeNoOp || a.Outcome == operatorActionOutcomeNoEffect {
			out.Outcome = operatorActionOutcomeSuperseded
		}
	case a.Outcome == operatorActionOutcomeFailed:
		out.State = operatorActionStateFailed
	case !a.At.IsZero() && now.Sub(a.At) >= stuckAfter:
		out.State = operatorActionStateStuck
	default:
		out.State = operatorActionStateWaiting
	}
	return out
}

// operatorActionVerdictFromDetail recovers verdict and rule from a record
// written before Verdict/Rule were stored ("hive decided: adopt-supersede
// (contributor-offline) — kept for the owner").
func operatorActionVerdictFromDetail(detail string) (verdict, rule string) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(detail), "hive decided: ")
	if !ok {
		return "", ""
	}
	rest, _, _ = strings.Cut(rest, " — ")
	verdict, tail, hasRule := strings.Cut(rest, " (")
	if hasRule {
		rule = strings.TrimSuffix(strings.TrimSpace(tail), ")")
	}
	return strings.TrimSpace(verdict), rule
}

func operatorActionClosedGrace() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(operatorActionClosedGraceEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return operatorActionClosedGraceDefault
}

// operatorClosedActions are the row actions whose applied outcome is a
// closed issue or PR.
var operatorClosedActions = []string{operatorActionCloseSuperseded, operatorActionWontFix, operatorActionCloseRead, operatorActionCloseIssue}

// delegatedCloseVerdicts are the delegate's verdicts that close an issue.
var delegatedCloseVerdicts = []string{string(delegatedecision.VerdictClose), string(delegatedecision.VerdictNotNow), string(delegatedecision.VerdictCloseDuplicate)}

// operatorActionClosedItem reports whether the item's newest recorded
// action closed it from the dashboard within grace of now: GitHub's list
// (and the poller's snapshot of it) lags the close by up to a poll, and
// the owner who just clicked Close must not see the row come back
// (hivecommons/hive#15436). Past the grace a row still listed open is
// real — reopened, or the close never landed — and shows again.
func operatorActionClosedItem(it StageTrackerItem, now time.Time, grace time.Duration) bool {
	a := it.LastOperatorAction
	if a == nil || a.Outcome != operatorActionOutcomeApplied {
		return false
	}
	// Let hive decide closes too, and Approve does on an issue the hive
	// verified as done.
	delegatedClose := it.Kind == "issue" && a.Action == operatorActionLetHiveDecide && slices.Contains(delegatedCloseVerdicts, a.Verdict)
	closed := a.Detail == operatorActionClosedDetail && (a.Action == operatorActionApprove || slices.Contains(operatorClosedActions, a.Action))
	if !delegatedClose && !closed {
		return false
	}
	return !a.At.IsZero() && now.Sub(a.At) < grace
}

// stageTrackerDropOperatorClosed removes the items operatorActionClosedItem
// matches, keeping order. Run after applyOperatorActions.
func stageTrackerDropOperatorClosed(items []StageTrackerItem, now time.Time, grace time.Duration) []StageTrackerItem {
	out := items[:0]
	for _, it := range items {
		if !operatorActionClosedItem(it, now, grace) {
			out = append(out, it)
		}
	}
	return out
}

// applyOperatorActions stamps last_operator_action / operator_action_count
// onto every tracker item with a record.
func (s *Server) applyOperatorActions(items []StageTrackerItem, now time.Time) {
	st := s.operatorActions()
	if st == nil {
		return
	}
	keys := st.Keys()
	if len(keys) == 0 {
		return
	}
	have := map[string]bool{}
	for _, k := range keys {
		have[k] = true
	}
	stuckAfter := operatorActionStuckAfter()
	store := s.stageStoreOrShared()
	for i := range items {
		it := &items[i]
		if !have[operatorActionKey(it.Repo, it.Number)] {
			continue
		}
		actions := st.List(it.Repo, it.Number)
		it.OperatorActionCount = len(actions)
		it.ownerWillDo = stageTrackerOwnerWillDo(*it, actions)
		var exec operatorActionExecution
		if len(actions) > 0 && actions[len(actions)-1].Outcome == operatorActionOutcomeExecuting {
			rec, hasRec := store.Get(stagelabels.Key(it.Repo, it.Number))
			exec = operatorActionExecutionFor(*it, rec, hasRec)
		}
		var release *operatorActionReleaseFacts
		if f, ok := s.operatorActionReleaseFactsFor(*it, actions); ok {
			release = &f
		}
		it.LastOperatorAction = stageTrackerOperatorActionFull(actions, it.Stage, it.Modifiers, it.History, now, stuckAfter, exec, release)
	}
}

// repoItemDetailResponse is GET /api/repos/{owner}/{repo}/items/{number}.
type repoItemDetailResponse struct {
	Repo                string                      `json:"repo"`
	Number              int                         `json:"number"`
	Stage               int                         `json:"stage,omitempty"`
	StageSlug           string                      `json:"stage_slug,omitempty"`
	OperatorActions     []OperatorAction            `json:"operator_actions"`
	OperatorActionCount int                         `json:"operator_action_count"`
	LastOperatorAction  *StageTrackerOperatorAction `json:"last_operator_action,omitempty"`
}

// handleRepoItemDetail answers the per-item detail: the stage the ledger
// knows and the full operator-action history.
func (s *Server) handleRepoItemDetail(w http.ResponseWriter, r *http.Request) {
	owner, repoName, number, ok := s.parseRepoItemPath(w, r)
	if !ok {
		return
	}
	repoFull := owner + "/" + repoName
	actions := s.operatorActions().List(repoFull, number)
	if actions == nil {
		actions = []OperatorAction{}
	}
	resp := repoItemDetailResponse{Repo: repoFull, Number: number, OperatorActions: actions, OperatorActionCount: len(actions)}
	var modifiers []string
	var history []StageTrackerHop
	var exec operatorActionExecution
	rec, hasRec := s.stageStoreOrShared().Get(stagelabels.Key(repoFull, number))
	if hasRec && rec.Stage != stagelabels.None {
		resp.Stage = rec.Stage.Number()
		resp.StageSlug = rec.Stage.Slug()
		history = stageTrackerHistory(rec)
	}
	var release *operatorActionReleaseFacts
	if it, ok := s.stageTrackerItemFor(repoFull, number); ok {
		resp.Stage, resp.StageSlug, modifiers, history = it.Stage, it.StageSlug, it.Modifiers, it.History
		exec = operatorActionExecutionFor(it, rec, hasRec)
		if f, ok := s.operatorActionReleaseFactsFor(it, actions); ok {
			release = &f
		}
	} else {
		exec = operatorActionExecutionFor(StageTrackerItem{Repo: repoFull, Number: number}, rec, hasRec)
	}
	resp.LastOperatorAction = stageTrackerOperatorActionFull(actions, resp.Stage, modifiers, history, time.Now().UTC(), operatorActionStuckAfter(), exec, release)
	jsonResponse(w, resp)
}

// stageTrackerItemFor finds repo#number in the current tracker build. The
// payload call stands: it builds the tracker when the cache is cold, as this
// lookup always did. But the row is read as this process built it
// (stageTrackerCache.items), not from the body the page is served: that one
// also carries the previous process's saved rows
// (stage_tracker_saved_board.go), which nothing that acts on a row may read.
// The rows are shared: the caller gets a copy.
func (s *Server) stageTrackerItemFor(repoFull string, number int) (StageTrackerItem, bool) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return StageTrackerItem{}, false
	}
	if body, _, _, _ := s.stageTrackerPayload(status, time.Now().UTC()); body == nil {
		return StageTrackerItem{}, false
	}
	s.stageTrackerCacheMu.Lock()
	items := s.stageTrackerCache.items
	s.stageTrackerCacheMu.Unlock()
	for _, it := range items {
		if it.Number == number && strings.EqualFold(it.Repo, repoFull) {
			return it, true
		}
	}
	return StageTrackerItem{}, false
}
