package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	pathpkg "path"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/reviewrules"
	"github.com/hivecommons/hive/pkg/worksource"
)

const acmmEvalTTL = time.Hour

const (
	acmmGitHubActionsAIID        = "acmm:github-actions-ai"
	acmmHiveAgentLoopProvider    = "Hive agent loop"
	acmmHiveAgentLoopLookbackDay = 30

	acmmReviewApplyID             = "acmm:copilot-review-apply"
	acmmHiveReviewFixLoopProvider = "Hive review-fix loop"

	acmmCrossSessionKnowledgeID    = "acmm:cross-session-knowledge"
	acmmHiveKnowledgeStoreProvider = "Hive knowledge store"

	acmmSessionSummaryID    = "acmm:session-summary"
	acmmSessionContinuityID = "acmm:session-continuity"
	acmmCorrectionCaptureID = "acmm:correction-capture"
)

// acmmPerPRNotesExampleBranch is the branch name the per-PR notes example
// path uses. It must stay a literal name: a <branch-name> placeholder trips
// the issue-template guard in CreateIssue (#22269).
const acmmPerPRNotesExampleBranch = "fix-login-timeout"

// acmmPerPRNotesHowToFix is the how-to-fix text of the session and
// correction criteria (hivecommons/hive#20678). Notes appended to one shared
// file make every concurrent PR conflict on it, so the gap issue asks for one
// file per PR, and the criteria accept that layout. example is a per-PR path
// that satisfies the criterion the issue is for.
func acmmPerPRNotesHowToFix(example string) string {
	return "Create one of the paths listed above. Keep notes that belong to one PR or session in a file of their own, " +
		"for example `" + example + "`, rather than appending an entry per PR to one shared file: " +
		"every PR open at the same time edits that file, so each merge sends the others into a conflict. " +
		"A shared file can still hold a short, curated summary that is edited deliberately. " +
		"Per-PR files accumulate, so prune them as the repository sees fit. " +
		"The ACMM evaluation checks for existence only and does not read the content."
}

// acmmLoadReviewArtifact reads Hive's recorded review verdicts. It is a
// variable so tests can hand the evaluator a fixture instead of the hive's
// real /data/review-verdicts.json.
var acmmLoadReviewArtifact = func() (review.Artifact, error) {
	return review.LoadArtifact("")
}

// acmmGitSourceFacts lists the facts of every ready knowledge git source. A
// git source is a repository's Markdown, so its facts reached the store
// through a merged commit rather than straight from an agent. It is a
// variable so tests can hand the evaluator facts without cloning a repository.
var acmmGitSourceFacts = func(api *knowledge.KnowledgeAPI) []knowledge.Fact {
	if api == nil {
		return nil
	}
	var facts []knowledge.Fact
	seen := make(map[string]bool)
	for _, info := range api.GitSources() {
		if !info.Ready || seen[info.Name] {
			continue
		}
		seen[info.Name] = true
		facts = append(facts, api.GitSourceFacts(info.Name, "")...)
	}
	return facts
}

// acmmReviewRuleFacts lists the entries of the review-rules channel the
// review-feedback sweep writes reviewer-stated rules into (#19046), or nil
// when that channel is not connected.
func acmmReviewRuleFacts(api *knowledge.KnowledgeAPI) []knowledge.Fact {
	if api == nil {
		return nil
	}
	store := api.GetVaultStore(reviewrules.VaultDir())
	if store == nil {
		return nil
	}
	return store.ListPages("")
}

// acmmRefreshDebounce is the floor under `?refresh=1` (#5877): an operator-
// forced re-evaluation still returns the cached result when the cache is
// younger than this, so holding the Re-evaluate button down cannot spend the
// GitHub API budget (a full refresh is up to ~29 GetContents calls per repo).
const acmmRefreshDebounce = time.Minute

const acmmLevelThreshold = 0.70

const acmmEvalTimeout = 30 * time.Second

const acmmPerRepoTimeout = 20 * time.Second

const acmmIssueLabelName = "acmm"

const acmmIssueLabelColor = "0075ca"

const acmmIssueLabelDesc = "ACMM criterion gap identified by hive evaluation"

// ACMMEvaluation is the combined codebase + operational ACMM evaluation result.
type ACMMEvaluation struct {
	CodebaseLevel     int               `json:"codebase_level"`
	CodebaseLevelName string            `json:"codebase_level_name"`
	OperationalLevel  int               `json:"operational_level"`
	OperationalName   string            `json:"operational_name"`
	OverallLevel      int               `json:"overall_level"`
	CriteriaTotal     int               `json:"criteria_total"`
	CriteriaPassed    int               `json:"criteria_passed"`
	LastEvaluatedAt   string            `json:"last_evaluated_at"`
	Levels            []ACMMLevelScore  `json:"levels"`
	CriteriaResults   []CriterionResult `json:"criteria_results,omitempty"`
	RepoResults       []RepoEvaluation  `json:"repo_results,omitempty"`
	Error             string            `json:"error,omitempty"`
	// IssueTracker is where "Open Issue" files by default for this hive —
	// "github" or "linear" — after resolving governor.acmm.issue_tracker
	// against the work source. The dashboard's tracker selector defaults
	// to it. WorkSourceType is governor.work_source.type ("" = github) so
	// the UI knows whether a non-GitHub choice exists at all.
	IssueTracker   string `json:"issue_tracker"`
	WorkSourceType string `json:"work_source_type,omitempty"`
	// Stale is set when the hour-long cache expired but the GitHub API
	// budget was not normal, so the full pass was deferred: the body is the
	// last evaluation (or an empty one if there was none yet) and
	// StaleReason says why. Neither field is ever stored in the cache.
	Stale       bool   `json:"stale,omitempty"`
	StaleReason string `json:"stale_reason,omitempty"`
}

// RepoEvaluation holds ACMM results for a single repository.
type RepoEvaluation struct {
	Repo            string            `json:"repo"`
	CodebaseLevel   int               `json:"codebase_level"`
	LevelName       string            `json:"level_name"`
	BlockedAtLevel  int               `json:"blocked_at_level"`
	CriteriaTotal   int               `json:"criteria_total"`
	CriteriaPassed  int               `json:"criteria_passed"`
	Levels          []ACMMLevelScore  `json:"levels"`
	CriteriaResults []CriterionResult `json:"criteria_results"`
	// MergeStrategy is the repo's effective merge strategy, so the merge-queue
	// row can offer an owner the serialized merge lane only when it is off.
	MergeStrategy string `json:"merge_strategy,omitempty"`
}

// ACMMLevelScore summarizes pass/fail for a single ACMM level.
//
// Two scores, deliberately. Score/Matched are what the panel displays and
// include waived criteria, so a repo whose capability moved off-repo reads
// full green. DetectedScore/Detected count only criteria met by finding the
// file, and Passed is computed from those alone.
//
// That split is what keeps waivers from being a way around the model. A
// waiver can close the distance between "passes this level" and "full green
// on this level"; it can never carry a level over the threshold. No amount of
// committed YAML advances a repo, so the mechanism cannot be used to claim a
// maturity level the repo has not earned — it can only stop punishing a repo
// for moving a capability somewhere the file check cannot see.
type ACMMLevelScore struct {
	Level     int     `json:"level"`
	Name      string  `json:"name"`
	Score     float64 `json:"score"`
	Threshold float64 `json:"threshold"`
	Passed    bool    `json:"passed"`
	Total     int     `json:"total"`
	Matched   int     `json:"matched"`
	// Detected is Matched minus waivers, and DetectedScore is its ratio.
	// Passed derives from DetectedScore, never from Score.
	Detected      int     `json:"detected"`
	DetectedScore float64 `json:"detected_score"`
	// Waived is Matched minus Detected, surfaced so the panel can mark the
	// level line without re-deriving it from the criteria list.
	Waived int `json:"waived,omitempty"`
}

// CriterionResult records whether an individual criterion was detected.
type CriterionResult struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Level    int      `json:"level"`
	Category string   `json:"category"`
	Patterns []string `json:"patterns"`
	Passed   bool     `json:"passed"`
	Repo     string   `json:"repo,omitempty"`
	// Waived is true when Passed was granted by the repository's .acmm.yml
	// rather than by finding one of Patterns. Such a criterion counts as met
	// in every score, so a waived repo still reads as full green — but the
	// flag travels with the result so the panel can say the evidence lives
	// off-repo instead of implying a file that is not there.
	Waived bool `json:"waived,omitempty"`
	// WaiverSatisfiedBy and WaiverReason carry the declaration verbatim.
	WaiverSatisfiedBy string `json:"waiver_satisfied_by,omitempty"`
	WaiverReason      string `json:"waiver_reason,omitempty"`
	// WaiverRepo is set on aggregate rows only, naming which repo's waiver
	// is being shown. Per-repo rows leave it empty because Repo already
	// answers that. When several repos waive the same criterion the
	// aggregate reports the first; the per-repo drill-down has the rest.
	WaiverRepo string `json:"waiver_repo,omitempty"`
	// SatisfiedBy records verified off-repo evidence supplied by Hive itself.
	// Unlike waivers, this is not repository-authored and can advance a level.
	SatisfiedBy     string `json:"satisfied_by,omitempty"`
	SatisfiedReason string `json:"satisfied_reason,omitempty"`
	// UnsatisfiedReason says why a failing capability check (today only
	// acmm:merge-queue with the serialized lane on) earned no credit.
	UnsatisfiedReason string `json:"unsatisfied_reason,omitempty"`
	// FileOnly is true when a criterion that Hive can verify (today only
	// acmm:merge-queue) passed solely because a marker file exists. It still
	// counts toward the level; the dashboard labels it "file only, not
	// verified".
	FileOnly bool `json:"file_only,omitempty"`
	// Unscored mirrors ACMMCriterion.Unscored: the row is listed as a
	// practice, can still be filed as a gap issue, and counts toward no
	// level total, CriteriaTotal or CriteriaPassed (#20125).
	Unscored bool `json:"unscored,omitempty"`
	// HiveUse and HiveUseNote mirror ACMMCriterion.HiveUse (#21514):
	// whether the hive reads the criterion's files ("used"), another tool
	// does ("other_tool"), or they are for people ("informational"), and
	// where. They are information only and change no score.
	HiveUse     ACMMHiveUse `json:"hive_use"`
	HiveUseNote string      `json:"hive_use_note,omitempty"`
	// Recommend, RecommendKind and RecommendReason are the advisory "hive
	// recommends" verdict for a failing row (#21515, acmm_recommend.go).
	// Empty on passed rows; they change no score and no selection.
	Recommend       ACMMRecommendation `json:"recommend,omitempty"`
	RecommendKind   ACMMRecommendKind  `json:"recommend_kind,omitempty"`
	RecommendReason string             `json:"recommend_reason,omitempty"`
}

// ACMMIssueRequest is the payload for creating an ACMM gap issue.
type ACMMIssueRequest struct {
	Repo         string `json:"repo"`
	CriterionID  string `json:"criterion_id"`
	CriterionLvl int    `json:"criterion_level"`
	// Tracker optionally overrides governor.acmm.issue_tracker for this one
	// request: "github" | "work_source". Empty = the configured default;
	// anything else is a 400.
	Tracker string `json:"tracker,omitempty"`
}

func (s *Server) handleACMMEvaluation(w http.ResponseWriter, r *http.Request) {
	opsLevel := s.detectCurrentLevel()
	opsName := acmmLevelNames[opsLevel]
	if opsName == "" {
		opsName = "Unknown"
	}

	// #5877: `?refresh=1` lets the operator bypass the hour-long TTL — the
	// panel drives a fix-and-verify loop, and a fix could not be verified for
	// up to an hour otherwise. It bypasses the TTL, not the cache machinery:
	// the request is served from cache when the entry is younger than the
	// debounce window, so a forced refresh is rate-limited server-side.
	ttl := acmmEvalTTL
	if r.URL.Query().Get("refresh") == "1" {
		ttl = acmmRefreshDebounce
	}

	s.acmmEvalMu.RLock()
	cached := s.acmmEvalCache
	cacheAge := time.Since(s.acmmEvalCachedAt)
	s.acmmEvalMu.RUnlock()

	if cached != nil && cacheAge < ttl {
		result := *cached
		result.OperationalLevel = opsLevel
		result.OperationalName = opsName
		result.OverallLevel = minInt(result.CodebaseLevel, opsLevel)
		s.stampACMMIssueTracker(&result)
		jsonResponse(w, result)
		return
	}

	s.acmmEvalMu.Lock()
	defer s.acmmEvalMu.Unlock()

	if s.acmmEvalCache != nil && time.Since(s.acmmEvalCachedAt) < ttl {
		result := *s.acmmEvalCache
		result.OperationalLevel = opsLevel
		result.OperationalName = opsName
		result.OverallLevel = minInt(result.CodebaseLevel, opsLevel)
		s.stampACMMIssueTracker(&result)
		jsonResponse(w, result)
		return
	}

	// The evaluation is an optional dashboard read worth ~10-40 GitHub calls
	// per repo, so it waits out a short API budget the way the eval loop's
	// optional sweeps do (SkipOptional: any mode but normal), serving the
	// last result marked stale. Nothing is cached here, so the next request
	// after the budget recovers runs the full pass.
	if reason, deferred := s.acmmBudgetDeferral(); deferred {
		var result ACMMEvaluation
		if s.acmmEvalCache != nil {
			result = *s.acmmEvalCache
		} else {
			result.Error = reason
		}
		result.Stale = true
		result.StaleReason = reason
		result.OperationalLevel = opsLevel
		result.OperationalName = opsName
		result.OverallLevel = minInt(result.CodebaseLevel, opsLevel)
		s.stampACMMIssueTracker(&result)
		jsonResponse(w, result)
		return
	}

	eval := s.evaluateAllRepos()
	eval.OperationalLevel = opsLevel
	eval.OperationalName = opsName
	eval.OverallLevel = minInt(eval.CodebaseLevel, opsLevel)

	s.acmmEvalCache = &eval
	s.acmmEvalCachedAt = time.Now()

	s.stampACMMIssueTracker(&eval)
	jsonResponse(w, eval)
}

// acmmAPIBudgetMode reads the hive's GitHub API budget mode; a var so tests
// can pin a mode without spending a real rate-limit window.
var acmmAPIBudgetMode = func(s *Server) (github.APIBudgetMode, github.APIBudgetSnapshot) {
	if s.deps == nil || s.deps.GHClient == nil {
		return github.APIBudgetNormal, github.APIBudgetSnapshot{}
	}
	return s.deps.GHClient.APIBudgetMode()
}

// acmmBudgetDeferral reports whether a full evaluation pass should wait for
// the API budget, and the reason the response carries while it does.
func (s *Server) acmmBudgetDeferral() (string, bool) {
	mode, snap := acmmAPIBudgetMode(s)
	if mode == github.APIBudgetNormal {
		return "", false
	}
	return fmt.Sprintf("GitHub API budget is %s (%d calls left), so the ACMM evaluation was not re-run; showing the last result until the budget recovers", mode, snap.Remaining), true
}

// stampACMMIssueTracker fills the tracker fields from live config. It runs
// on every response, cached or not, so a config edit shows up in the UI
// without waiting for the hour-long evaluation cache to expire.
func (s *Server) stampACMMIssueTracker(eval *ACMMEvaluation) {
	eval.IssueTracker = acmmIssueDestinationGitHub
	if s.deps == nil || s.deps.Config == nil {
		return
	}
	eval.WorkSourceType = s.deps.Config.Governor.WorkSource.Type
	eval.IssueTracker = s.acmmIssueDestination(s.deps.Config.Governor.ACMM.EffectiveIssueTracker())
}

// handleACMMCreateIssue files an issue for a failed ACMM criterion — on
// GitHub (the default) or, when governor.acmm.issue_tracker is work_source
// and the backlog is Linear, on the Linear team mapped to the repo. The
// request's `tracker` field overrides the config for one click.
func (s *Server) handleACMMCreateIssue(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var req ACMMIssueRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Repo == "" || req.CriterionID == "" {
		http.Error(w, "repo and criterion_id are required", http.StatusBadRequest)
		return
	}

	var criterion *ACMMCriterion
	for i := range universalCriteria {
		if universalCriteria[i].ID == req.CriterionID {
			criterion = &universalCriteria[i]
			break
		}
	}
	if criterion == nil {
		http.Error(w, "unknown criterion", http.StatusBadRequest)
		return
	}

	if s.deps == nil || s.deps.Config == nil {
		http.Error(w, "config not loaded", http.StatusInternalServerError)
		return
	}
	// Per-click override beats the configured default; an unknown value is
	// the caller's mistake, not a reason to fall back to GitHub.
	tracker, err := s.deps.Config.Governor.ACMM.ResolveACMMIssueTracker(req.Tracker)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	owner := s.deps.Config.Project.Org
	if owner == "" {
		http.Error(w, "org not configured", http.StatusInternalServerError)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), acmmEvalTimeout)
	defer cancel()

	title, body := acmmIssueContentFor(criterion, s.deps.Config, owner+"/"+req.Repo)
	// A personal-account repo cannot turn on GitHub's merge queue, so its
	// merge-queue ticket explains the serialized merge lane instead. Only this
	// criterion pays for the owner lookup; organization repos keep today's
	// ticket, as does any repo whose owner type cannot be read.
	personalMergeQueue := criterion.ID == acmmMergeQueueID && s.acmmRepoOwnedByUser(ctx, owner, req.Repo)
	if personalMergeQueue {
		title, body = acmmMergeQueuePersonalIssueContent(criterion, req.Repo)
	}

	// Invocation-attribution trail: this issue is created by the hive on an
	// operator's dashboard action — stamp the (config-gated) visible trailer
	// and, after creation, record the (unconditional) audit entry: the same
	// two layers the PR-request watcher applies (see pkg/github/attribution.go).
	meta := github.InvocationMeta{Agent: github.AttributionAgentDashboard}
	if s.deps.Config.Governor.AttributionTrailerEnabled() {
		body = github.AppendTrailer(body, meta)
	}

	if s.acmmIssueDestination(tracker) == acmmIssueDestinationLinear {
		s.createACMMLinearIssue(ctx, w, r, req.Repo, title, body, meta)
		return
	}

	if s.deps.GHClient == nil {
		http.Error(w, "GitHub client not available", http.StatusInternalServerError)
		return
	}
	ghClient := s.deps.GHClient.GoGitHub()
	if ghClient == nil {
		http.Error(w, "GitHub client not initialized", http.StatusInternalServerError)
		return
	}

	_, _, labelErr := ghClient.Issues.CreateLabel(ctx, owner, req.Repo, &gh.Label{
		Name:        gh.Ptr(acmmIssueLabelName),
		Description: gh.Ptr(acmmIssueLabelDesc),
		Color:       gh.Ptr(acmmIssueLabelColor),
	})
	labelExists := labelErr == nil || strings.Contains(labelErr.Error(), "already_exists")

	var labels []string
	if labelExists {
		labels = acmmIssueLabels(personalMergeQueue)
	}

	// The consolidating create reuses an open issue with the same subject or
	// file set instead of filing a duplicate gap issue (#11578).
	issue, err := s.deps.GHClient.CreateIssue(ctx, github.CreateIssueRequest{
		Repo: owner + "/" + req.Repo, Title: title, Body: body, Labels: labels,
		Origin: config.OriginSourceDashboard, ConsolidateOpen: true,
	})
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("ACMM gap issue create failed",
				"repo", owner+"/"+req.Repo, "criterion", criterion.ID, "error", err)
		}
		http.Error(w, fmt.Sprintf("failed to create issue: %v", err), http.StatusInternalServerError)
		return
	}
	// Unconditional audit entry — written even with the trailer toggled off.
	s.auditFromRequest(r, github.AuditActionHiveIssueCreated,
		meta.AuditDetail(
			"repo", owner+"/"+req.Repo,
			"number", strconv.Itoa(issue.Number),
			"url", issue.URL,
			"tracker", acmmIssueDestinationGitHub,
			"flow", "acmm-eval"), "")

	jsonResponse(w, map[string]interface{}{
		"tracker":      acmmIssueDestinationGitHub,
		"issue_number": issue.Number,
		"issue_url":    issue.URL,
		"labels":       labels,
	})
}

// Where an ACMM gap issue actually lands, after resolving
// config.ACMMIssueTrackerWorkSource against the hive's work source. These
// are the values of the `tracker` field in the /api/acmm/issue response and
// of ACMMEvaluation.IssueTracker.
const (
	acmmIssueDestinationGitHub = "github"
	acmmIssueDestinationLinear = "linear"
)

// acmmIssueDestination maps a resolved tracker choice to a destination.
// work_source resolves to Linear only when the backlog is Linear; every
// other work source (GitHub Issues, GitHub Projects, Jira — which has no
// write path — or unset) files on GitHub exactly as before.
func (s *Server) acmmIssueDestination(tracker string) string {
	if tracker == config.ACMMIssueTrackerWorkSource && s.deps != nil && s.deps.Config != nil &&
		s.deps.Config.Governor.WorkSource.Type == "linear" {
		return acmmIssueDestinationLinear
	}
	return acmmIssueDestinationGitHub
}

// acmmLinearSource builds a Linear adapter from the hive's work_source
// config for the issueCreate write. It is constructed per request — the
// config can be edited live from the dashboard and the adapter is a thin
// HTTP wrapper, so there is nothing worth caching.
func (s *Server) acmmLinearSource() (*worksource.LinearSource, error) {
	lc := s.deps.Config.Governor.WorkSource.Linear
	if strings.TrimSpace(lc.APIKey) == "" {
		return nil, fmt.Errorf("work_source.linear.api_key not configured")
	}
	if len(lc.Teams) == 0 {
		return nil, fmt.Errorf("work_source.linear.teams is empty")
	}
	teams := make([]worksource.LinearTeamConfig, len(lc.Teams))
	for i, t := range lc.Teams {
		teams[i] = worksource.LinearTeamConfig{Key: t.Key, Repo: t.Repo}
	}
	return worksource.NewLinearSource(worksource.LinearConfig{
		APIKey:  lc.APIKey,
		Teams:   teams,
		BaseURL: s.acmmLinearBaseURL,
		Logger:  s.logger,
	}, nil), nil
}

// createACMMLinearIssue files the gap issue on the Linear team mapped to
// repo (see LinearSource.TeamForRepo) and writes the same audit entry the
// GitHub path does, with tracker=linear so the trail says where it went.
func (s *Server) createACMMLinearIssue(ctx context.Context, w http.ResponseWriter, r *http.Request, repo, title, body string, meta github.InvocationMeta) {
	src, err := s.acmmLinearSource()
	if err != nil {
		http.Error(w, fmt.Sprintf("Linear issue tracker not available: %v", err), http.StatusInternalServerError)
		return
	}
	team, ok := src.TeamForRepo(repo)
	if !ok {
		http.Error(w, "Linear issue tracker not available: no teams configured", http.StatusInternalServerError)
		return
	}
	issue, err := src.CreateIssue(ctx, team.Key, title, body)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to create issue: %v", err), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, github.AuditActionHiveIssueCreated,
		meta.AuditDetail(
			"repo", s.deps.Config.Project.Org+"/"+repo,
			"number", strconv.Itoa(issue.Number),
			"identifier", issue.Identifier,
			"url", issue.URL,
			"tracker", acmmIssueDestinationLinear,
			"team", team.Key,
			"flow", "acmm-eval"), "")

	jsonResponse(w, map[string]interface{}{
		"tracker":      acmmIssueDestinationLinear,
		"issue_number": issue.Number,
		"identifier":   issue.Identifier,
		"issue_url":    issue.URL,
		"team":         team.Key,
	})
}

// acmmIssueContent renders the title and Markdown body of a gap issue for
// criterion. It is tracker-agnostic: GitHub and Linear receive byte-identical
// text (before the attribution trailer), so an operator switching trackers
// sees the same issue either way.
func acmmIssueContent(criterion *ACMMCriterion) (title, body string) {
	return acmmIssueContentFor(criterion, nil, "")
}

// acmmIssueContentFor is acmmIssueContent for one repository of the hive
// described by cfg: its hive-use line and "How to fix" say whether this hive
// reads what the issue asks for in that repository (#22276). A nil cfg gives
// the catalogue's static text.
func acmmIssueContentFor(criterion *ACMMCriterion, cfg *config.Config, fullRepo string) (title, body string) {
	levelName := acmmLevelNames[criterion.Level]
	if levelName == "" {
		levelName = "Unknown"
	}

	title = fmt.Sprintf("[ACMM L%d] Add %s", criterion.Level, criterion.Name)

	advance := fmt.Sprintf("Adding any one of these will satisfy this criterion and help the repository "+
		"advance to ACMM Level %d (%s).", criterion.Level, levelName)
	if !criterion.Scored() {
		advance = "This criterion is listed as a recommended practice and is not scored: " +
			"adding one of these does not change the repository's ACMM level, and a repository " +
			"without them can still pass every level."
	}

	howToFix := acmmIssueHowToFix(criterion)
	if criterion.ID == acmmCrossSessionKnowledgeID && !acmmKnowledgeIndexed(cfg, fullRepo) {
		howToFix = "This hive will not read this repository's `docs/knowledge/`: it indexes that folder with no " +
			"configuration only in its primary repository, and only while `knowledge.git_sources` is empty. " +
			"For the hive to read it, an operator must add this repository as a `knowledge.git_sources` entry. " +
			"Without that, the folder is notes for people and other tools only.\n\n" + howToFix
	}
	hiveUse, hiveUseNote := criterion.HiveUseFor(cfg, fullRepo)

	// The summary, recommended file, "Do not change" list and check step
	// give the contributor agent that picks the issue up something to
	// choose by and a way to verify its change (#22275).
	body = fmt.Sprintf("%s\n\n"+
		"## ACMM Gap: %s\n\n"+
		"**Level:** L%d %s\n"+
		"**Category:** %s\n"+
		"**Criterion ID:** `%s`\n"+
		"%s\n\n"+
		"### What's needed\n\n"+
		"%s\n\n"+
		"### Why it matters\n\n"+
		"%s\n\n"+
		"### How to fix\n\n"+
		"%s%s\n\n"+
		"### Do not change\n\n"+
		"%s\n\n"+
		"### Check\n\n"+
		"%s\n\n"+
		"---\n"+
		"*Opened by Hive ACMM Evaluation*",
		acmmIssueSummaryLine(criterion),
		criterion.Name,
		criterion.Level, levelName,
		criterion.Category,
		criterion.ID,
		acmmHiveUseLine(hiveUse, hiveUseNote),
		acmmIssueWhatsNeeded(criterion, advance),
		acmmCriterionWhyItMatters(criterion.Level, criterion.Category),
		howToFix,
		acmmIssueHiveReadsNote(hiveUse),
		acmmIssueDoNotChange(criterion),
		acmmIssueCheckStep(criterion),
	)
	return title, body
}

// acmmCriterionHowToFix is the "How to fix" paragraph of a gap issue. Most
// criteria ask for one of the listed files. The review-apply criterion
// matches workflow file names only, and the workflow it asks for takes
// reviewer text as model input with a token that can push, so its issue
// names the alternatives instead of telling an agent to add that workflow.
// The cross-session-knowledge criterion credits several paths, but Hive's
// knowledge store reads only some of them with no configuration, so its
// issue names the path Hive indexes at boot (#20128).
func acmmCriterionHowToFix(criterion *ACMMCriterion) string {
	if criterion.ID == acmmCrossSessionKnowledgeID {
		return "Create `docs/knowledge/` and add at least one fact. When `knowledge.git_sources` is unset, " +
			"Hive adds the primary repository's `docs/knowledge/` (or `src/docs/knowledge/`) as a git " +
			"knowledge source at boot and indexes it with no further configuration. " +
			"Each fact is a Markdown file (`.md` or `.markdown`) with YAML front matter; Hive's indexer reads " +
			"no other file type, so `knowledge.jsonl` passes this criterion but gives Hive's agents no facts. " +
			"`.knowledge/` and `docs/reflections/` are indexed only after you add them as a knowledge git source. " +
			"The ACMM evaluation checks for existence only and does not read the content."
	}
	if criterion.ID == acmmReviewApplyID {
		return "The ACMM evaluation matches these workflow file names only and does not read their content. " +
			"A workflow that applies review feedback takes reviewer text as model input and needs a token " +
			"that can push to the repository, so it adds a second trust boundary. " +
			"Two alternatives satisfy this criterion without one: Hive's review-fix loop passes it when Hive " +
			"has requested changes on a PR and then reviewed a new head of that PR within the last " +
			fmt.Sprintf("%d days", acmmHiveAgentLoopLookbackDay) +
			", and a `.acmm.yml` waiver at the repository root can declare that the work happens elsewhere " +
			"(see Hive's `acmm-waivers.md` documentation; a waiver marks the row but does not advance a level)."
	}
	// The example file name is a concrete branch name, not a <branch-name>
	// placeholder: CreateIssue refuses a body that still carries an
	// angle-bracket template placeholder, so a placeholder here made these
	// gap issues impossible to file (#22269).
	switch criterion.ID {
	case acmmSessionSummaryID, acmmSessionContinuityID:
		return acmmPerPRNotesHowToFix(".claude/sessions/" + acmmPerPRNotesExampleBranch + ".md")
	case acmmCorrectionCaptureID:
		return acmmPerPRNotesHowToFix(".claude/memory/corrections/" + acmmPerPRNotesExampleBranch + ".md")
	}
	return "Create one of the files listed above. The ACMM evaluation checks for file existence — " +
		"the content can follow your project's conventions."
}

func acmmCriterionWhyItMatters(level int, category string) string {
	switch category {
	case "prerequisite":
		return "Prerequisites are foundational — without test suites, CI/CD, and templates, AI agents lack the guardrails needed for safe autonomous work."
	case "feedback-loop":
		return "Feedback loops let agents learn from outcomes. Metrics, review rubrics, and automated review application create the signal that drives improvement."
	case "learning":
		return "Learning artifacts (memory, corrections, session summaries) let agents carry context across sessions instead of starting cold each time."
	case "governance":
		return "Governance ensures agents operate within boundaries — safety models, structural gates, and risk assessment prevent autonomous drift."
	case "observability":
		return "Observability makes agent behavior visible — dashboards, metrics, and quality reports let humans audit what agents are doing."
	case "self-tuning":
		return "Self-tuning means the system adjusts its own quality thresholds based on observed outcomes, reducing the need for manual calibration."
	case "autonomy":
		return "Autonomy criteria enable agents to operate independently — generating issues, orchestrating multi-agent workflows, and managing merge queues."
	case "traceability":
		return "Traceability links agent actions to outcomes, making it possible to audit decisions and understand why changes were made."
	default:
		return fmt.Sprintf("This criterion is part of ACMM Level %d, which requires a minimum set of capabilities before advancing to the next level.", level)
	}
}

// evaluateAllRepos scans all configured repos and produces aggregate + per-repo results.
func (s *Server) evaluateAllRepos() ACMMEvaluation {
	if s.deps == nil || s.deps.Config == nil {
		return ACMMEvaluation{
			Error:           "config not loaded",
			LastEvaluatedAt: time.Now().UTC().Format(time.RFC3339),
		}
	}

	owner := s.deps.Config.Project.Org
	if owner == "" {
		return ACMMEvaluation{
			Error:           "org not configured",
			LastEvaluatedAt: time.Now().UTC().Format(time.RFC3339),
		}
	}

	repos := s.deps.Config.Project.Repos
	if len(repos) == 0 && s.deps.Config.Project.PrimaryRepo != "" {
		repos = []string{s.deps.Config.Project.PrimaryRepo}
	}
	if len(repos) == 0 {
		return ACMMEvaluation{
			Error:           "no repos configured",
			LastEvaluatedAt: time.Now().UTC().Format(time.RFC3339),
		}
	}

	if s.deps.GHClient == nil {
		return ACMMEvaluation{
			Error:           "GitHub client not available",
			LastEvaluatedAt: time.Now().UTC().Format(time.RFC3339),
		}
	}
	ghClient := s.deps.GHClient.GoGitHub()
	if ghClient == nil {
		return ACMMEvaluation{
			Error:           "GitHub client not initialized",
			LastEvaluatedAt: time.Now().UTC().Format(time.RFC3339),
		}
	}

	var repoEvals []RepoEvaluation
	// Aggregate: a criterion passes if it passes in ANY repo.
	aggPassed := make(map[string]bool)
	// aggDetected tracks the stronger claim — passed in some repo by actually
	// finding the file. A criterion that is only ever waived is still passed
	// fleet-wide, but the aggregate row says so rather than presenting a
	// waiver as a detection.
	aggDetected := make(map[string]bool)
	aggWaiver := make(map[string]CriterionResult)
	aggHiveCredit := make(map[string]CriterionResult)
	// aggFileOnly: passed somewhere only on a marker file Hive could not
	// verify. Weaker than Hive credit, stronger than a waiver (it scores).
	aggFileOnly := make(map[string]bool)
	activitySnap, activityReady := collect.ActivitySnapshot{}, false
	if s.deps != nil && s.deps.Activity != nil {
		activitySnap, activityReady = s.deps.Activity.Snapshot()
	}
	now := time.Now()
	reviewArtifact, reviewErr := acmmLoadReviewArtifact()
	reviewReady := reviewErr == nil
	knowledgeCredited, knowledgeReason := hiveKnowledgeStoreCredit(s.knowledgePrimerStatus(),
		acmmGitSourceFacts(s.deps.Knowledge), acmmReviewRuleFacts(s.deps.Knowledge))

	for _, repo := range repos {
		ctx, cancel := context.WithTimeout(context.Background(), acmmPerRepoTimeout)
		dirCache := s.prefetchDirectories(ctx, owner, repo)
		waivers := s.fetchACMMWaivers(ctx, owner, repo, dirCache)

		var results []CriterionResult
		for _, c := range universalCriteria {
			passed := s.checkCriterion(ctx, owner, repo, c, dirCache)
			res := CriterionResult{
				ID:       c.ID,
				Name:     c.Name,
				Level:    c.Level,
				Category: c.Category,
				Patterns: c.Patterns,
				Passed:   passed,
				Repo:     repo,
				Unscored: c.Unscored,
			}
			res.HiveUse, res.HiveUseNote = c.HiveUseFor(s.deps.Config, owner+"/"+repo)
			// A waiver is only consulted when detection failed, so a repo
			// that later adds the real file stops depending on it silently
			// and the declaration becomes a no-op rather than a lie.
			if c.ID == acmmMergeQueueID {
				s.applyMergeQueueCredit(ctx, ghClient, owner, repo, &res)
			}
			if !res.Passed {
				if w, ok := waivers[c.ID]; ok {
					res.Passed = true
					res.Waived = true
					res.WaiverSatisfiedBy = w.SatisfiedBy
					res.WaiverReason = w.Reason
				}
			}
			if !res.Passed && c.ID == acmmGitHubActionsAIID {
				fullRepo := owner + "/" + repo
				if ok, reason := hiveAgentLoopCredit(activitySnap, activityReady, fullRepo, now); ok {
					res.Passed = true
					res.SatisfiedBy = acmmHiveAgentLoopProvider
					res.SatisfiedReason = reason
				}
			}
			// Hive's own review-fix loop is verified evidence held by Hive,
			// so unlike a waiver it counts as detected. It is consulted only
			// when no file was found, and it replaces a waiver because it is
			// the stronger claim.
			if !passed && c.ID == acmmReviewApplyID && reviewReady {
				if ok, reason := hiveReviewFixLoopCredit(reviewArtifact, owner+"/"+repo, now); ok {
					res.Passed = true
					res.Waived = false
					res.WaiverSatisfiedBy = ""
					res.WaiverReason = ""
					res.SatisfiedBy = acmmHiveReviewFixLoopProvider
					res.SatisfiedReason = reason
				}
			}
			// Hive's own knowledge store is the same kind of verified evidence
			// for cross-session knowledge (#20128): kicks are primed from it,
			// and it holds reviewed facts. It is hive-wide, so it credits every
			// repository alike.
			if !passed && c.ID == acmmCrossSessionKnowledgeID && knowledgeCredited {
				res.Passed = true
				res.Waived = false
				res.WaiverSatisfiedBy = ""
				res.WaiverReason = ""
				res.SatisfiedBy = acmmHiveKnowledgeStoreProvider
				res.SatisfiedReason = knowledgeReason
			}
			results = append(results, res)
			if res.Passed {
				aggPassed[c.ID] = true
				if res.Waived {
					if _, seen := aggWaiver[c.ID]; !seen {
						aggWaiver[c.ID] = res
					}
				} else if res.SatisfiedBy != "" {
					if _, seen := aggHiveCredit[c.ID]; !seen {
						aggHiveCredit[c.ID] = res
					}
				} else if res.FileOnly {
					aggFileOnly[c.ID] = true
				} else {
					aggDetected[c.ID] = true
				}
			}
		}
		facts := acmmRecommendFactsFor(s.deps.Config, owner+"/"+repo, dirCache)
		if acmmNeedsBranchRules(results, facts) {
			s.addACMMBranchRules(ctx, owner, repo, &facts)
		}
		cancel()
		annotateACMMRecommendations(results, facts)

		scored := s.scoreResults(results)
		repoEvals = append(repoEvals, RepoEvaluation{
			Repo:            repo,
			CodebaseLevel:   scored.CodebaseLevel,
			LevelName:       scored.CodebaseLevelName,
			BlockedAtLevel:  acmmBlockedAtLevel(scored.Levels),
			CriteriaTotal:   scored.CriteriaTotal,
			CriteriaPassed:  scored.CriteriaPassed,
			Levels:          scored.Levels,
			CriteriaResults: scored.CriteriaResults,
			MergeStrategy:   s.deps.Config.RepoMergeStrategy(repo),
		})
	}

	// Build aggregate criterion results (pass if ANY repo has it).
	var aggResults []CriterionResult
	for _, c := range universalCriteria {
		row := CriterionResult{
			ID:       c.ID,
			Name:     c.Name,
			Level:    c.Level,
			Category: c.Category,
			Patterns: c.Patterns,
			Passed:   aggPassed[c.ID],
			Unscored: c.Unscored,
		}
		row.HiveUse, row.HiveUseNote = acmmAggregateHiveUse(c, s.deps.Config, owner, repos)
		// Mark the aggregate waived only when no repo detected the real
		// thing. One repo holding the file makes the fleet-wide claim true
		// on its own, and a waiver elsewhere should not dilute that.
		if row.Passed && !aggDetected[c.ID] {
			if h, ok := aggHiveCredit[c.ID]; ok {
				row.SatisfiedBy = h.SatisfiedBy
				row.SatisfiedReason = h.SatisfiedReason
				row.Repo = h.Repo
			} else if aggFileOnly[c.ID] {
				row.FileOnly = true
			} else if w, ok := aggWaiver[c.ID]; ok {
				row.Waived = true
				row.WaiverSatisfiedBy = w.WaiverSatisfiedBy
				row.WaiverReason = w.WaiverReason
				row.WaiverRepo = w.Repo
			}
		}
		aggResults = append(aggResults, row)
	}

	annotateACMMAggregateRecommendations(aggResults, repoEvals)
	eval := s.scoreResults(aggResults)
	eval.RepoResults = repoEvals
	return eval
}

// acmmAggregateHiveUse is the fleet-wide hive-use marker: "used" when the
// hive reads the criterion's files in any evaluated repository, otherwise
// the first repository's marker (#22276).
func acmmAggregateHiveUse(c ACMMCriterion, cfg *config.Config, owner string, repos []string) (ACMMHiveUse, string) {
	if len(repos) == 0 {
		return c.HiveUse()
	}
	for _, repo := range repos {
		if use, note := c.HiveUseFor(cfg, owner+"/"+repo); use == ACMMHiveUseUsed {
			return use, note
		}
	}
	return c.HiveUseFor(cfg, owner+"/"+repos[0])
}

// prefetchDirectories fetches directory listings for parent dirs that
// many criteria share, reducing individual API calls.
func (s *Server) prefetchDirectories(ctx context.Context, owner, repo string) map[string]map[string]bool {
	cache := make(map[string]map[string]bool)

	dirs := []string{
		"",                  // root
		".github",           // templates, configs
		".github/workflows", // CI workflows
		".github/ISSUE_TEMPLATE",
		".github/prompts",
		".github/agents",
		".claude",
		"docs",
		"docs/security",
	}

	// GoGitHub() is nil-receiver safe and returns nil, so the deref below would
	// panic on a hive running without GitHub credentials. Sibling handlers
	// guard the same way.
	ghClient := s.deps.GHClient.GoGitHub()
	if ghClient == nil {
		return cache
	}
	ctx = github.WithRESTCaller(ctx, "hive:acmm_prefetch")
	for _, dir := range dirs {
		// A dir under one already known missing (docs/security once docs
		// was a 404) is recorded as empty without a call.
		if acmmKnownMissing(cache, dir) {
			cache[dir] = map[string]bool{}
			continue
		}
		_, dirContents, _, err := ghClient.Repositories.GetContents(ctx, owner, repo, dir, nil)
		if err != nil {
			// Only a 404 proves the dir is absent, and recording it lets every
			// literal pattern under it answer "no" without its own call. A
			// rate limit, 5xx or timeout proves nothing, so the dir stays
			// unrecorded and its patterns are looked up one by one.
			if acmmPathNotFound(err) {
				cache[dir] = map[string]bool{}
			}
			continue
		}
		entries := make(map[string]bool)
		for _, entry := range dirContents {
			name := entry.GetName()
			entryType := entry.GetType()
			entries[name] = true
			if entryType == "dir" {
				entries[name+"/"] = true
			}
		}
		cache[dir] = entries
	}

	return cache
}

// checkCriterion returns true if any of the criterion's patterns exist in the repo.
func (s *Server) checkCriterion(ctx context.Context, owner, repo string, c ACMMCriterion, dirCache map[string]map[string]bool) bool {
	for _, pattern := range c.Patterns {
		if s.patternExists(ctx, owner, repo, pattern, dirCache) {
			return true
		}
	}
	if c.AnyDepth {
		return s.nestedPatternExists(ctx, owner, repo, c.Patterns, dirCache)
	}
	return false
}

// acmmTreeCacheKey is the dirCache slot holding the recursive repo tree. It
// cannot collide with a directory path because it contains a NUL byte.
const acmmTreeCacheKey = "\x00tree"

// acmmNestedMaxDepth caps how many path segments below the repo root a
// nested directory match may sit.
const acmmNestedMaxDepth = 6

// acmmNestedExcludedDirs are never searched for nested matches: vendored or
// generated trees would otherwise satisfy criteria for repos that have none.
var acmmNestedExcludedDirs = map[string]bool{
	"node_modules": true, "vendor": true, "third_party": true, ".git": true,
}

// nestedPatternExists reports whether any directory pattern (for example
// "tests/") exists below the repo root, using one recursive tree listing
// shared across criteria. File patterns and globs are skipped: config files
// such as codecov.yml are only read from fixed locations, and workflow globs
// only match the root .github/workflows directory. When the tree is
// truncated or cannot be fetched the answer is false (root-only behavior).
func (s *Server) nestedPatternExists(ctx context.Context, owner, repo string, patterns []string, dirCache map[string]map[string]bool) bool {
	paths, ok := dirCache[acmmTreeCacheKey]
	if !ok {
		paths = map[string]bool{}
		cacheable := false
		if ghClient := s.deps.GHClient.GoGitHub(); ghClient != nil {
			ref := "HEAD"
			if r, _, err := ghClient.Repositories.Get(ctx, owner, repo); err == nil && r.GetDefaultBranch() != "" {
				ref = r.GetDefaultBranch()
			}
			tree, _, err := ghClient.Git.GetTree(github.WithRESTCaller(ctx, "hive:acmm_tree"), owner, repo, ref, true)
			if err == nil {
				cacheable = true
				if !tree.GetTruncated() {
					for _, e := range tree.Entries {
						paths[e.GetPath()] = true
					}
				}
			}
		}
		// Cache only definitive results so a transient error is retried.
		if dirCache != nil && cacheable {
			dirCache[acmmTreeCacheKey] = paths
		}
	}
	for _, pattern := range patterns {
		if !strings.HasSuffix(pattern, "/") || strings.ContainsAny(pattern, "*?[") {
			continue
		}
		clean := strings.TrimSuffix(pattern, "/")
		for p := range paths {
			if nestedDirMatch(p, clean) {
				return true
			}
		}
	}
	return false
}

// nestedDirMatch reports whether path p contains directory name dir as a
// segment below the root, outside excluded trees and within the depth cap.
func nestedDirMatch(p, dir string) bool {
	segs := strings.Split(p, "/")
	if len(segs) > acmmNestedMaxDepth {
		segs = segs[:acmmNestedMaxDepth]
	}
	for i, seg := range segs {
		if acmmNestedExcludedDirs[seg] {
			return false
		}
		if seg == dir && i > 0 {
			return true
		}
	}
	return false
}

func hiveAgentLoopCredit(snap collect.ActivitySnapshot, ready bool, fullRepo string, now time.Time) (bool, string) {
	if !ready || fullRepo == "" {
		return false, ""
	}
	cutoff := now.Add(-time.Duration(acmmHiveAgentLoopLookbackDay) * 24 * time.Hour)
	for _, repo := range snap.Repos {
		if repo.Repo != fullRepo {
			continue
		}
		if newestHiveActivity(repo).Before(cutoff) {
			return false, ""
		}
		return true, fmt.Sprintf("managed repo with Hive agent activity in the last %d days", acmmHiveAgentLoopLookbackDay)
	}
	return false, ""
}

// hiveKnowledgeStoreCredit reports whether Hive's own knowledge store
// satisfies acmm:cross-session-knowledge: the kick primer is registered, so
// agent sessions are primed from the store, and the store holds at least one
// approved fact that a person reviewed. Only two origins count: git-source
// facts, which reached the repository through a merged commit, and reviewer
// rules from the review-rules channel. Bead-synth facts and every other
// vault are left out, because the bead synthesizer writes approved facts with
// no human review.
func hiveKnowledgeStoreCredit(primer KnowledgePrimerStatus, gitFacts, ruleFacts []knowledge.Fact) (bool, string) {
	if !primer.Registered {
		return false, ""
	}
	git := 0
	for _, f := range gitFacts {
		if f.EffectiveState() == knowledge.StateApproved {
			git++
		}
	}
	rules := 0
	for _, f := range ruleFacts {
		if f.Type == knowledge.PinnedFactType && f.EffectiveState() == knowledge.StateApproved {
			rules++
		}
	}
	if git+rules == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("Hive primes agent kicks from its knowledge store, which holds %d approved git-source fact(s) and %d approved reviewer rule(s); bead-synth facts are not counted, and the store is hive-wide rather than per repository", git, rules)
}

// hiveReviewFixLoopCredit reports whether Hive's recorded review verdicts
// show its review-fix loop at work in fullRepo: for one PR, an aggregate that
// asked for changes (changes_requested or reject) at head A, and an aggregate
// at a different head B whose earliest report arrived after the latest report
// for head A and within the lookback window. That is, Hive asked for changes,
// the PR got a new head, and Hive reviewed that head. Only PRs Hive itself
// wrote count: on a contributor PR a person may have pushed the fix, which is
// no evidence that an agent applied review feedback.
func hiveReviewFixLoopCredit(art review.Artifact, fullRepo string, now time.Time) (bool, string) {
	if fullRepo == "" {
		return false, ""
	}
	cutoff := now.Add(-time.Duration(acmmHiveAgentLoopLookbackDay) * 24 * time.Hour)
	byPR := make(map[int][]review.Aggregate)
	for _, agg := range art.Items {
		if agg.Number <= 0 || agg.HeadSHA == "" || !strings.EqualFold(agg.Repo, fullRepo) {
			continue
		}
		byPR[agg.Number] = append(byPR[agg.Number], agg)
	}
	numbers := make([]int, 0, len(byPR))
	for n := range byPR {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	for _, n := range numbers {
		aggs := byPR[n]
		if !reviewFixLoopHiveAuthored(aggs) {
			continue
		}
		for _, a := range aggs {
			if a.Verdict != review.VerdictChangesRequested && a.Verdict != review.VerdictReject {
				continue
			}
			latestA, ok := reviewReceiptBound(a.ReportReceipts, true)
			if !ok {
				continue
			}
			for _, b := range aggs {
				if review.SameHeadSHA(b.HeadSHA, a.HeadSHA) {
					continue
				}
				earliestB, ok := reviewReceiptBound(b.ReportReceipts, false)
				if !ok || !earliestB.After(latestA) || earliestB.Before(cutoff) {
					continue
				}
				return true, fmt.Sprintf("Hive requested changes on PR #%d and reviewed a new head within the last %d days", n, acmmHiveAgentLoopLookbackDay)
			}
		}
	}
	return false, ""
}

// reviewFixLoopHiveAuthored reports whether any recorded aggregate for the PR
// knows it to be Hive-authored.
func reviewFixLoopHiveAuthored(aggs []review.Aggregate) bool {
	for _, a := range aggs {
		if a.HiveAuthoredKnown && a.HiveAuthored {
			return true
		}
	}
	return false
}

// reviewReceiptBound returns the latest (latest=true) or earliest arrival
// time among receipts, ignoring zero times. ok is false when none is set.
func reviewReceiptBound(receipts []review.ReportReceipt, latest bool) (time.Time, bool) {
	var bound time.Time
	found := false
	for _, r := range receipts {
		if r.ReceivedAt.IsZero() {
			continue
		}
		if !found || (latest && r.ReceivedAt.After(bound)) || (!latest && r.ReceivedAt.Before(bound)) {
			bound = r.ReceivedAt
			found = true
		}
	}
	return bound, found
}

func newestHiveActivity(repo collect.RepoActivity) time.Time {
	var newest time.Time
	for _, stat := range []collect.ActivityActionStat{
		repo.Issues,
		repo.PRs,
		repo.Comments,
		repo.Merges,
		repo.Claims,
		repo.Reviews,
		repo.Advisory,
		repo.Reconciled,
	} {
		if stat.Count == 0 || stat.NewestAt == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339, stat.NewestAt)
		if err != nil {
			continue
		}
		if ts.After(newest) {
			newest = ts
		}
	}
	return newest
}

// patternExists checks a literal file/directory path or a path.Match glob in
// a file's basename. Parent directories are literal, not recursive globs.
func (s *Server) patternExists(ctx context.Context, owner, repo, path string, dirCache map[string]map[string]bool) bool {
	isDir := strings.HasSuffix(path, "/")
	cleanPath := strings.TrimSuffix(path, "/")

	parent := ""
	base := cleanPath
	if idx := strings.LastIndex(cleanPath, "/"); idx >= 0 {
		parent = cleanPath[:idx]
		base = cleanPath[idx+1:]
	}

	if strings.ContainsAny(base, "*?[") && !isDir {
		entries, ok := dirCache[parent]
		if !ok && acmmKnownMissing(dirCache, parent) {
			dirCache[parent] = map[string]bool{}
			return false
		}
		if !ok {
			ghClient := s.deps.GHClient.GoGitHub()
			if ghClient == nil {
				return false
			}
			_, contents, _, err := ghClient.Repositories.GetContents(github.WithRESTCaller(ctx, "hive:acmm_pattern_exists"), owner, repo, parent, nil)
			if err != nil {
				// Cache a 404 so sibling glob patterns under the same parent
				// do not each re-issue the listing. Any other error is not
				// evidence the dir is absent, so it is not cached.
				if dirCache != nil && acmmPathNotFound(err) {
					dirCache[parent] = map[string]bool{}
				}
				return false
			}
			entries = make(map[string]bool, len(contents))
			for _, entry := range contents {
				entries[entry.GetName()] = true
				if entry.GetType() == "dir" {
					entries[entry.GetName()+"/"] = true
				}
			}
			if dirCache != nil {
				dirCache[parent] = entries
			}
		}
		for name, exists := range entries {
			if !exists || strings.HasSuffix(name, "/") || entries[name+"/"] {
				continue
			}
			if matched, _ := pathpkg.Match(base, name); matched {
				return true
			}
		}
		return false
	}

	if entries, ok := dirCache[parent]; ok {
		if isDir {
			return entries[base+"/"] || entries[base]
		}
		return entries[base]
	}
	if acmmKnownMissing(dirCache, parent) {
		return false
	}

	ghClient := s.deps.GHClient.GoGitHub()
	if ghClient == nil {
		return false
	}
	_, _, _, err := ghClient.Repositories.GetContents(github.WithRESTCaller(ctx, "hive:acmm_pattern_exists"), owner, repo, cleanPath, nil)
	return err == nil
}

// acmmPathNotFound reports whether err is GitHub answering 404 for the path.
// Rate limits (*gh.RateLimitError, *gh.AbuseRateLimitError), other statuses
// and transport errors all return false.
func acmmPathNotFound(err error) bool {
	var ghErr *gh.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound
}

// acmmKnownMissing reports whether dir lies under a path dirCache records
// with no entries: one whose listing was a 404, or one that is a file. Git
// stores no empty directories, so nothing can exist below either. A
// non-empty listing that lacks the next path component proves nothing here.
func acmmKnownMissing(dirCache map[string]map[string]bool, dir string) bool {
	for dir != "" {
		parent := ""
		if idx := strings.LastIndex(dir, "/"); idx >= 0 {
			parent = dir[:idx]
		}
		if entries, ok := dirCache[parent]; ok && len(entries) == 0 {
			return true
		}
		dir = parent
	}
	return false
}

// scoreResults calculates per-level scores and the overall codebase level.
// Unscored results stay in CriteriaResults for the panel but are left out of
// every total, so they neither raise nor lower a level (#20125).
func (s *Server) scoreResults(results []CriterionResult) ACMMEvaluation {
	type levelBucket struct {
		total    int
		matched  int
		detected int
	}
	buckets := make(map[int]*levelBucket)

	totalPassed, totalScored := 0, 0
	for _, r := range results {
		if r.Unscored {
			continue
		}
		totalScored++
		b, ok := buckets[r.Level]
		if !ok {
			b = &levelBucket{}
			buckets[r.Level] = b
		}
		b.total++
		if r.Passed {
			b.matched++
			totalPassed++
			if !r.Waived {
				b.detected++
			}
		}
	}

	levels := make([]int, 0, len(buckets))
	for lvl := range buckets {
		levels = append(levels, lvl)
	}
	sort.Ints(levels)

	var levelScores []ACMMLevelScore
	for _, lvl := range levels {
		b := buckets[lvl]
		score, detectedScore := float64(0), float64(0)
		if b.total > 0 {
			score = float64(b.matched) / float64(b.total)
			detectedScore = float64(b.detected) / float64(b.total)
		}
		name := acmmLevelNames[lvl]
		if name == "" {
			name = "Unknown"
		}
		levelScores = append(levelScores, ACMMLevelScore{
			Level:     lvl,
			Name:      name,
			Score:     score,
			Threshold: acmmLevelThreshold,
			// Deliberately detectedScore, not score. See ACMMLevelScore.
			Passed:        detectedScore >= acmmLevelThreshold,
			Total:         b.total,
			Matched:       b.matched,
			Detected:      b.detected,
			DetectedScore: detectedScore,
			Waived:        b.matched - b.detected,
		})
	}

	codebaseLevel := 0
	for _, ls := range levelScores {
		if ls.Passed {
			codebaseLevel = ls.Level
		} else {
			break
		}
	}

	// When L0 passes, the achieved level is L1 (prerequisites met).
	// The criteria levels jump 0→2 with no L1 criteria defined,
	// so passing L0 means you've reached L1.
	if codebaseLevel == 0 {
		for _, ls := range levelScores {
			if ls.Level == 0 && ls.Passed {
				codebaseLevel = 1
				break
			}
		}
	}

	codeLevelName := acmmLevelNames[codebaseLevel]
	if codeLevelName == "" {
		codeLevelName = "None"
	}

	return ACMMEvaluation{
		CodebaseLevel:     codebaseLevel,
		CodebaseLevelName: codeLevelName,
		CriteriaTotal:     totalScored,
		CriteriaPassed:    totalPassed,
		LastEvaluatedAt:   time.Now().UTC().Format(time.RFC3339),
		Levels:            levelScores,
		CriteriaResults:   results,
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func acmmBlockedAtLevel(levels []ACMMLevelScore) int {
	for _, level := range levels {
		if !level.Passed {
			return level.Level
		}
	}
	return -1
}
