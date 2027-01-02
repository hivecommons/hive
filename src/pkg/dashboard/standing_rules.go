package dashboard

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/sentinel"
	"github.com/hivecommons/hive/pkg/standingrules"
)

// Standing rules the owner can accept (hivecommons/hive#28824, the second
// layer of adjudicator self-tuning). When the owner keeps deciding one exact
// kind of item the same way — ten decisions, all the same, over fourteen
// days, none taken back — the hive may propose "approve these from now on?".
// The hive never adopts a rule by itself: a proposal waits for the owner
// (these endpoints), an accepted rule is listed and removable with one call,
// and it stops at the first decision that differs.
//
// The switch is hub.adjudicator_self_tuning (off / observe / on), which
// starts at observe: the bounds are scanned and the candidates are listed,
// but nothing is proposed. A rule's answer is a recommendation only — the
// adjudication fact check (#28801) still runs on every item a rule touches,
// and nothing here writes to any item.
//
// What teaches: the owner's own row decisions (operator_actions.go), the
// closed set of typed verbs below — never free-text directions, never the
// hive's own delegated decisions. What never teaches, and what a rule never
// covers: an untrusted author's item, an untrusted person's decision, the
// sentinel's items, red-team items, ADOPTERS, and anything the ACMM level
// caps. A decision whose facts cannot be read from the forge teaches
// nothing: the feed fails closed rather than record a guess.

const (
	auditStandingRuleAccept  = "standing_rule_accept"
	auditStandingRuleDecline = "standing_rule_decline"
	auditStandingRuleRemove  = "standing_rule_remove"
)

// standingRulesPath is where the store persists; tests point it at a temp
// file (or "" for memory only).
var standingRulesPath = "/data/standing-rules.json"

// standingRulesTeachingActions are the row-decision verbs that answer a row's
// ask with one typed answer, so deciding the same kind of item the same way
// is a pattern worth proposing. A typed direction ("close it, the fix is
// upstream") is free text and never one; the hive's own let-hive-decide is
// not a person's decision; watching, holding and rerouting answer no ask.
var standingRulesTeachingActions = map[string]bool{
	operatorActionApprove:         true,
	operatorActionAllowCI:         true,
	operatorActionMergeNow:        true,
	operatorActionQueueMerge:      true,
	operatorActionCloseIssue:      true,
	operatorActionCloseSuperseded: true,
	operatorActionWontFix:         true,
	operatorActionCloseRead:       true,
	operatorActionAdopt:           true,
	operatorActionAdoptNow:        true,
	operatorActionAcceptTriage:    true,
}

// standingRulesTakeBackActions are the owner's row decisions that reverse an
// earlier teaching decision on the same item: releasing a queued merge, or
// putting the item on hold, back to the agents, or back for re-authoring.
// Applied by the owner on an item the log holds a decision for, each marks
// that decision taken back, so it stops counting as evidence and stops an
// accepted rule of its kind (the issue's "none taken back" bound).
var standingRulesTakeBackActions = map[string]bool{
	operatorActionReleaseQueue:     true,
	operatorActionHold:             true,
	operatorActionGiveBackToAgents: true,
	operatorActionReauthor:         true,
}

// standingRulesFactsFunc reads one decided item's author, GitHub author
// association and changed files from the forge for the feed. A test seam;
// nil in production means the forge reads in standingRulesItemFacts.
var standingRulesFactsFunc func(ctx context.Context, repoFull string, number int, kind string) (author, association string, files []string, err error)

// standingRulesItemForFunc resolves the row of the item a decision answered,
// so the feed classifies the item as the person saw it. A test seam; nil in
// production means the stage tracker's own lookup.
var standingRulesItemForFunc func(s *Server, repoFull string, number int) (StageTrackerItem, bool)

// standingRulesFactsTimeout bounds every forge read the decision feed makes
// for one decision (the pull request and its changed files together).
const standingRulesFactsTimeout = 10 * time.Second

// standingRules is the server's store, opened on first use.
func (s *Server) standingRules() *standingrules.Store {
	if s == nil {
		return nil
	}
	s.standingRulesOnce.Do(func() {
		if s.standingRulesInst == nil {
			s.standingRulesInst = standingrules.New(standingRulesPath)
		}
	})
	return s.standingRulesInst
}

// adjudicatorSelfTuningMode is the effective hub.adjudicator_self_tuning.
func (s *Server) adjudicatorSelfTuningMode() string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.AdjudicatorSelfTuningObserve
	}
	return s.deps.Config.HubView().AdjudicatorSelfTuningMode()
}

// standingRulesSensitivePaths is the sensitive-path set the feed classifies
// with: the shipped defaults, this hive's security.sensitive_paths, and the
// sentinel's effective set for the repository — its own repo_policies
// override when one stands, otherwise sentinel.sensitive_paths, which the
// sentinel reads in place of the defaults when set. The feed unions them all
// rather than replacing: the exclusion is a floor, so a rule can never cover
// a path any lane watches, however far an operator narrowed the sentinel.
// Without the union an operator-added sentinel path could accumulate
// evidence before the periodic sweep labels its items.
func (s *Server) standingRulesSensitivePaths(repoFull string) []string {
	paths := slices.Clone(sentinel.DefaultSensitivePaths)
	if s != nil && s.deps != nil && s.deps.Config != nil {
		paths = append(paths, s.deps.Config.Security.SensitivePaths...)
		if sent, overridden := s.deps.Config.RepoSentinelSensitivePaths(repoFull); overridden || len(s.deps.Config.Sentinel.SensitivePaths) > 0 {
			paths = append(paths, sent...)
		}
	}
	return paths
}

// standingRulesItemFacts reads a decided item's author, author association
// and exact changed-file set from the forge. A pull request whose file list
// GitHub cut short answers incomplete: nothing is concluded from a partial
// list, so the decision teaches nothing (fail closed, the same rule
// ListPRChangedFiles applies to the merge gate).
func (s *Server) standingRulesItemFacts(ctx context.Context, repoFull string, number int, kind string) (author, association string, files []string, err error) {
	if read := standingRulesFactsFunc; read != nil {
		return read(ctx, repoFull, number, kind)
	}
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return "", "", nil, errors.New("no github client")
	}
	owner, repo, ok := strings.Cut(strings.ToLower(strings.TrimSpace(repoFull)), "/")
	if !ok || owner == "" || repo == "" || number <= 0 {
		return "", "", nil, errors.New("not a repository item")
	}
	ghc := s.deps.GHClient.GoGitHub()
	if kind == "pr" {
		pr, _, err := ghc.PullRequests.Get(ctx, owner, repo, number)
		if err != nil {
			return "", "", nil, err
		}
		changed, err := ghpkg.ListPRChangedFiles(ctx, ghc, owner, repo, pr)
		if err != nil {
			return "", "", nil, err
		}
		for _, f := range changed {
			files = append(files, f.Filename)
			// A rename's old path counts too, as the workflow-approval
			// classifier reads it: moving a workflow file out of its
			// directory is still a change to what CI executes.
			if f.PreviousFilename != "" && f.PreviousFilename != f.Filename {
				files = append(files, f.PreviousFilename)
			}
		}
		return pr.GetUser().GetLogin(), pr.GetAuthorAssociation(), files, nil
	}
	issue, _, err := ghc.Issues.Get(ctx, owner, repo, number)
	if err != nil {
		return "", "", nil, err
	}
	return issue.GetUser().GetLogin(), issue.GetAuthorAssociation(), nil, nil
}

// standingRulesShape classifies the change from the files the hive read,
// never from an item's words: a pull request that changes what CI executes
// is "workflow-files", any other change "plain", an issue "issue".
func standingRulesShape(kind string, files []string) string {
	if kind != "pr" {
		return "issue"
	}
	for _, f := range files {
		if intent.PathMatchesAny(f, ghpkg.WorkflowDefinitionPaths) {
			return "workflow-files"
		}
	}
	return "plain"
}

// noteStandingRuleDecision folds one applied row decision into the
// standing-rules store, and proposes when the switch is on. It writes
// nothing to the item and nothing to the forge; the worst a taught rule can
// do is a wrong recommendation, which the person and the fact check still
// stand behind.
func (s *Server) noteStandingRuleDecision(repoFull string, number int, action, actor, outcome string) {
	if s == nil {
		return
	}
	if s.adjudicatorSelfTuningMode() == config.AdjudicatorSelfTuningOff {
		return
	}
	if outcome != operatorActionOutcomeApplied {
		return
	}
	if standingRulesTakeBackActions[action] {
		s.noteStandingRuleTakeBack(repoFull, number, action, actor)
		return
	}
	if !standingRulesTeachingActions[action] {
		return
	}
	resolve := s.standingRulesCachedRow
	if standingRulesItemForFunc != nil {
		resolve = func(repoFull string, number int) (StageTrackerItem, bool) {
			return standingRulesItemForFunc(s, repoFull, number)
		}
	}
	item, ok := resolve(repoFull, number)
	if !ok {
		// No row, no facts the hive read itself: the decision cannot be
		// classified, so it teaches nothing. Say so, so a quiet log does
		// not hide a cold tracker cache.
		if s.logger != nil {
			s.logger.Info("[standing-rules] decision not recorded; the item is not in the tracker cache (board not served yet, or the item is not on it)",
				"repo", repoFull, "number", number, "action", action)
		}
		return
	}
	ctx := context.Background()
	if s.deps != nil && s.deps.Ctx != nil {
		ctx = s.deps.Ctx
	}
	// The forge reads run on the decide request's goroutine after the
	// response is written, so bound them: a degraded forge costs one
	// decision its record (logged below), never an open-ended hold.
	ctx, cancel := context.WithTimeout(ctx, standingRulesFactsTimeout)
	defer cancel()
	author, association, files, err := s.standingRulesItemFacts(ctx, repoFull, number, item.Kind)
	if err != nil {
		if s.logger != nil {
			s.logger.Info("[standing-rules] decision not recorded; the item's facts could not be read",
				"repo", repoFull, "number", number, "action", action, "error", err.Error())
		}
		return
	}
	authorTrusted := s.standingRulesAuthorTrusted(author, association)
	now := time.Now().UTC()
	d := standingrules.Decision{
		Facts: standingrules.Facts{
			Repo: repoFull, Files: files, Shape: standingRulesShape(item.Kind, files),
			AuthorTrusted: authorTrusted,
		},
		Number: number, Action: action,
		// Only the owner's own decisions teach: a repository writer may
		// decide a row, but the pattern the owner is asked to accept must
		// be the owner's. A writer's decision is kept as history and never
		// counts as evidence.
		Actor: actor, ActorTrusted: s.isOwnerLogin(actor), At: now,
		Excluded: s.standingRulesExclusions(item, action, files, s.standingRulesSensitivePaths(repoFull)),
	}
	if err := s.standingRules().Record(d); err != nil {
		if s.logger != nil {
			s.logger.Warn("[standing-rules] decision not recorded", "repo", repoFull, "number", number, "error", err.Error())
		}
		return
	}
	if s.adjudicatorSelfTuningMode() != config.AdjudicatorSelfTuningOn {
		return
	}
	if r, err := s.standingRules().Propose(now); err != nil && s.logger != nil {
		s.logger.Warn("[standing-rules] proposal failed", "error", err.Error())
	} else if r != nil && s.logger != nil {
		s.logger.Info("[standing-rules] proposed a standing rule for the owner",
			"rule", r.ID, "repo", r.Facts.Repo, "action", r.Action, "decisions", r.Evidence.Count)
	}
}

// noteStandingRuleTakeBack folds the owner's reversal of an earlier decision
// into the store. It needs no forge read: the store matches on the item's
// ref, and a reversal of an item it holds nothing for changes nothing.
func (s *Server) noteStandingRuleTakeBack(repoFull string, number int, action, actor string) {
	if !s.isOwnerLogin(actor) {
		return
	}
	err := s.standingRules().Record(standingrules.Decision{
		Facts:  standingrules.Facts{Repo: repoFull},
		Number: number, Action: action, Actor: actor, ActorTrusted: true,
		At: time.Now().UTC(), TakenBack: true,
	})
	if err != nil && s.logger != nil {
		s.logger.Warn("[standing-rules] reversal not recorded", "repo", repoFull, "number", number, "error", err.Error())
	}
}

// standingRulesCachedRow finds repo#number among the rows the tracker cache
// already holds, stale or not, and never builds one: the decide request must
// not pay the tracker rebuild, and a cached row is the snapshot the person
// decided on by construction. No cached row means no classification.
func (s *Server) standingRulesCachedRow(repoFull string, number int) (StageTrackerItem, bool) {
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

// standingRulesAuthorTrusted is the feed's author-trust rule: the hive's own
// author login, or the same reporter-trust predicate admission uses.
func (s *Server) standingRulesAuthorTrusted(author, association string) bool {
	author = strings.TrimSpace(author)
	if author == "" {
		return false
	}
	if s.deps != nil && s.deps.GHClient != nil && s.deps.GHClient.IsHiveAuthorLogin(author) {
		return true
	}
	if s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.Project.IssueFilter.ReporterTrustTrusts(author, association)
}

// standingRulesExclusions states, from facts the hive already read, why the
// decided item always needs the owner whatever a rule says: the sentinel
// flagged it, it is the red-team lane's work, it says who is listed as an
// adopter, or the ACMM level caps this decision to a person. A change on a
// sensitive path excludes every decision, whatever the verb (action is kept
// for callers and future per-verb bounds).
func (s *Server) standingRulesExclusions(item StageTrackerItem, _ string, files []string, sensitivePaths []string) standingrules.Exclusions {
	ex := standingrules.Exclusions{
		Sentinel:    item.SentinelAlert,
		RedTeam:     s.standingRulesRedTeamItem(item),
		Adopters:    standingRulesTouchesAdopters(files),
		LevelCapped: standingRulesLevelCapped(item),
	}
	// Every teaching verb is excluded on a protected path, allow-ci
	// included: a rule that recommended starting the held runs of a change
	// to what CI executes would rest on a merge-gate property this layer
	// neither enforces nor tests, and the issue bounds protected paths
	// absolutely (hivecommons/hive#28824).
	for _, f := range files {
		if intent.PathMatchesAny(f, sensitivePaths) {
			ex.ProtectedPath = true
			break
		}
	}
	return ex
}

// standingRulesRedTeamItem reports whether the row is the red-team lane's
// work: its author is an agent the config scopes as red-team, matched by
// name as IsRedTeamAgent matches an agent absent from the roster. An empty
// author reads as not red-team, which only fails towards teaching nothing.
func (s *Server) standingRulesRedTeamItem(item StageTrackerItem) bool {
	author := strings.TrimSpace(item.Author)
	if author == "" || s.deps == nil || s.deps.Config == nil {
		return false
	}
	return s.deps.Config.IsRedTeamAgent(author)
}

// standingRulesLevelCapped reports whether the ACMM level in force caps this
// item's decision to a person: the row carries nothing but the level gate,
// or the lane's merge kind is the level gate.
func standingRulesLevelCapped(item StageTrackerItem) bool {
	return item.levelGateOnly || item.laneMergeKind == askpolicy.MergeKindLevelGate
}

// standingRulesTouchesAdopters reports whether the change says who is listed
// as an adopter: an adopters.md in any directory and any case, as the merge
// gate's own adoptersFiles rule reads it.
func standingRulesTouchesAdopters(files []string) bool {
	for _, f := range files {
		if strings.EqualFold(path.Base(strings.TrimSpace(f)), "adopters.md") {
			return true
		}
	}
	return false
}

// handleStandingRulesList answers the owner's standing-rules page: the mode,
// every rule with its state, what the bounds would propose next (observe
// mode's evidence), and how many decisions the log holds.
func (s *Server) handleStandingRulesList(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	mode := s.adjudicatorSelfTuningMode()
	rules, decisions := s.standingRules().List()
	var candidates []standingrules.Rule
	if mode != config.AdjudicatorSelfTuningOff {
		candidates = s.standingRules().Candidates(time.Now().UTC())
	}
	jsonResponse(w, map[string]any{
		"mode": mode, "rules": rules, "candidates": candidates, "decisions_recorded": decisions,
		"store_notice": s.standingRules().Notice(),
	})
}

// handleStandingRuleAccept records the owner's acceptance of a proposal.
// Only this call adopts a rule; the hive never does it by itself.
func (s *Server) handleStandingRuleAccept(w http.ResponseWriter, r *http.Request) {
	s.standingRuleOwnerCall(w, r, auditStandingRuleAccept, func(actor string, now time.Time) (standingrules.Rule, error) {
		return s.standingRules().Accept(strings.TrimSpace(r.PathValue("id")), actor, now)
	})
}

// handleStandingRuleDecline records the owner's refusal; the kind then stays
// out for sixty days.
func (s *Server) handleStandingRuleDecline(w http.ResponseWriter, r *http.Request) {
	s.standingRuleOwnerCall(w, r, auditStandingRuleDecline, func(actor string, now time.Time) (standingrules.Rule, error) {
		return s.standingRules().Decline(strings.TrimSpace(r.PathValue("id")), actor, now)
	})
}

// handleStandingRuleRemove takes an accepted rule off with one call.
func (s *Server) handleStandingRuleRemove(w http.ResponseWriter, r *http.Request) {
	s.standingRuleOwnerCall(w, r, auditStandingRuleRemove, func(actor string, now time.Time) (standingrules.Rule, error) {
		return s.standingRules().Remove(strings.TrimSpace(r.PathValue("id")), actor, now)
	})
}

// standingRuleOwnerCall runs one owner call on a rule: the owner gate, the
// store call, the audit record and the answer, with the status each store
// error carries.
func (s *Server) standingRuleOwnerCall(w http.ResponseWriter, r *http.Request, audit string, call func(actor string, now time.Time) (standingrules.Rule, error)) {
	if !requireOwnerRole(w, r) {
		return
	}
	rule, err := call(requestUser(r), time.Now().UTC())
	if err != nil {
		if errors.Is(err, standingrules.ErrUnknownRule) {
			jsonError(w, err.Error(), http.StatusNotFound)
			return
		}
		jsonError(w, err.Error(), http.StatusConflict)
		return
	}
	s.auditFromRequest(r, audit, auditDetail("rule", rule.ID, "state", rule.State), rule.Action)
	jsonResponse(w, map[string]any{"ok": true, "rule": rule})
}

// registerStandingRulesRoutes mounts the owner's standing-rules page
// (hivecommons/hive#28824): the listing of proposals, accepted rules and what
// observe mode would propose, and the three mutations, the owner's accept,
// decline and one-click remove. Called last from RegisterAPI so the
// api-reference citations stay put.
func registerStandingRulesRoutes(s *Server) {
	s.mux.HandleFunc("GET /api/adjudicator/standing-rules", s.handleStandingRulesList)
	s.mux.HandleFunc("POST /api/adjudicator/standing-rules/{id}/accept", s.handleStandingRuleAccept)
	s.mux.HandleFunc("POST /api/adjudicator/standing-rules/{id}/decline", s.handleStandingRuleDecline)
	s.mux.HandleFunc("POST /api/adjudicator/standing-rules/{id}/remove", s.handleStandingRuleRemove)
}

// noteOperatorDecision records one owner row action with everything that
// learns from decisions: the adjudicator's track record, then the
// standing-rules feed. The feed classifies from the rows the tracker cache
// already holds and never rebuilds it (standingRulesCachedRow), so the decide
// request pays no tracker rebuild and the row is the snapshot the person
// decided on. It does read the forge for a pull request's author and changed
// files, bounded by standingRulesFactsTimeout.
func (s *Server) noteOperatorDecision(repoFull string, number int, a OperatorAction) {
	s.adjudicatorNoteDecision(repoFull, number, a)
	s.noteStandingRuleDecision(repoFull, number, a.Action, a.Actor, a.Outcome)
	s.noteSelfTuningDecision()
}
