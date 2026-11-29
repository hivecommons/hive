package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// renovateRebaseNeverMarker is the line Renovate writes into every PR body it
// opens when the repo's config sets `rebaseWhen: never`. Such a PR is never
// rebased on its own: only ticking the rebase/retry checkbox refreshes it.
const renovateRebaseNeverMarker = "♻ **Rebasing**: Never, or you tick the rebase/retry checkbox."

// renovateBotAuthor is the only dependency bot whose rebase policy this sweep
// reads from the PR body (hivecommons/hive#11558). Other bots, and Renovate
// PRs without the never marker, are handed off only after depBotConflictGrace.
const renovateBotAuthor = "renovate[bot]"

// depBotConflictLedgerPath sits beside the fix-loop ledger on the PVC so a
// restart never re-posts the conflict comment (hivecommons/hive#11558).
const depBotConflictLedgerPath = "/data/metrics/dependency-bot-conflicts.json"

// depBotPRReader is the read side the sweep needs beyond the enumerated
// snapshot: the PR body (github.PullRequest keeps none) and, for a tracked PR
// that left the snapshot, whether it was closed. *github.Client satisfies it.
type depBotPRReader interface {
	GetPRBody(ctx context.Context, repo string, number int) (string, error)
	GetPRState(ctx context.Context, repo string, number int) (github.PRState, error)
}

// depBotConflictRecord is the durable record for one PR. HeadSHA is the head
// the hand-off comment was posted for and Reason why (depBotHandoff*; empty
// is a conflict): at most one comment per head SHA and reason.
// LabelApplied means needs-human was added BY THIS SWEEP and is believed
// present; it is the only needs-human label the undo path may remove.
type depBotConflictRecord struct {
	HeadSHA      string    `json:"head_sha"`
	Reason       string    `json:"reason,omitempty"`
	CommentedAt  time.Time `json:"commented_at"`
	LabelApplied bool      `json:"label_applied,omitempty"`
}

type depBotConflictStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]*depBotConflictRecord

	// noMarker remembers, in memory only, the head SHA whose body lacked the
	// rebaseWhen-never marker, so an unrelated conflicting bot PR costs one
	// body GET per head rather than one per pass.
	noMarker map[string]string

	// observed holds the persisted grace clocks (dependency_bot_handoffs.go);
	// holds, in memory only, the automerge sweep's terminal required-check
	// holds per PR head.
	observed map[string]*depBotObservation
	holds    map[string]depBotHold

	// rebase holds the persisted stranded-branch records
	// (dependency_bot_rebase_request.go); branchFacts, in memory only, what
	// each PR's commit list said about its current head.
	rebase      map[string]*depBotRebaseState
	branchFacts map[string]depBotBranchFacts

	// adopt holds the persisted red-CI adoption requests, one per bot head
	// (dependency_bot_adopt.go).
	adopt map[string]*depBotAdoptRecord

	// redIssues holds, persisted, the repository issue filed per PR for a
	// red bump, and redHeads, in the same file, each PR's recent red heads
	// for the cross-head rule (dependency_bot_red_issue.go).
	redIssues map[string]*depBotRedIssueRecord
	redHeads  map[string]*depBotRedHeads
	// redWaitLogged remembers, in memory only, the parked-head wait last
	// logged per PR before the repository issue check, so an unchanged
	// wait is logged once (dependency_bot_red_issue.go).
	redWaitLogged map[string]depBotRedWait

	// staleRedLast holds, persisted, the last stale-red rebase request per
	// PR, kept across the bot's new heads (stale_red_bot_rebase.go).
	staleRedLast map[string]*depBotStaleRedAsk
	// staleRedNotOwnLabel remembers, in memory only, the head per PR whose
	// needs-human label events did not show the App's own label, so the
	// stale-red pass reads them once per head
	// (stale_red_bot_rebase.go).
	staleRedNotOwnLabel map[string]string
	// queueRejectedSettled remembers, in memory only, the head per PR the
	// merge-queue trigger judged without a request (no rebase/retry box,
	// someone else's commits, a refusal), so it is judged once per head
	// (dependency_bot_rebase_request.go). A request itself is the persisted
	// rebase record.
	queueRejectedSettled map[string]string
}

func loadDepBotConflictStore(path string) *depBotConflictStore {
	s := &depBotConflictStore{
		path:     path,
		entries:  map[string]*depBotConflictRecord{},
		noMarker: map[string]string{},
		observed: loadDepBotObservations(depBotObservedPath(path)),
		holds:    map[string]depBotHold{},

		rebase:      loadDepBotRebaseStates(depBotRebasePath(path)),
		branchFacts: map[string]depBotBranchFacts{},

		adopt: loadDepBotAdoptRecords(depBotAdoptPath(path)),

		staleRedLast: loadDepBotStaleRedAsks(depBotStaleRedPath(path)),
	}
	s.redIssues, s.redHeads = loadDepBotRedIssueFile(depBotRedIssuePath(path))
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	var m map[string]*depBotConflictRecord
	if json.Unmarshal(data, &m) == nil && m != nil {
		s.entries = m
	}
	return s
}

var (
	depBotConflictStoreOnce sync.Once
	depBotConflictStoreVal  *depBotConflictStore
)

func getDepBotConflictStore() *depBotConflictStore {
	depBotConflictStoreOnce.Do(func() {
		depBotConflictStoreVal = loadDepBotConflictStore(depBotConflictLedgerPath)
	})
	return depBotConflictStoreVal
}

func (s *depBotConflictStore) get(key string) (depBotConflictRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[key]
	if e == nil {
		return depBotConflictRecord{}, false
	}
	return *e, true
}

func (s *depBotConflictStore) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.entries))
	for k := range s.entries {
		out = append(out, k)
	}
	return out
}

// markCommented records that the hand-off comment for reason is on the PR for
// headSHA. Called BEFORE the label call, mirroring escalation.Store.MarkEscalated:
// once the comment is posted nothing may post it again, whatever the label does.
func (s *depBotConflictStore) markCommented(key, headSHA, reason string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[key] = &depBotConflictRecord{HeadSHA: headSHA, Reason: reason, CommentedAt: at}
	delete(s.observed, key)
	s.saveLocked()
	s.saveObservedLocked()
}

// setLabelApplied mirrors escalation.Store.MarkLabelApplied (true) and records
// a completed undo (false).
func (s *depBotConflictStore) setLabelApplied(key string, applied bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[key]; e != nil {
		e.LabelApplied = applied
	}
	s.saveLocked()
}

func (s *depBotConflictStore) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, key)
	s.saveLocked()
}

func (s *depBotConflictStore) lacksMarker(key, headSHA string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sha, ok := s.noMarker[key]
	return ok && sha == headSHA
}

func (s *depBotConflictStore) rememberNoMarker(key, headSHA string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noMarker[key] = headSHA
}

func (s *depBotConflictStore) saveLocked() {
	if s.path == "" {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		_ = os.Rename(tmp, s.path)
	}
}

// dependencyBotHandoffCandidate is the cheap, call-free half of selection: an
// open, non-draft dependency-bot PR (github.IsDependencyBotAuthor) that is not already
// parked (needs-human, hold, do-not-merge). dependencyBotHandoffReason says
// whether it needs a person.
func dependencyBotHandoffCandidate(pr github.PullRequest) bool {
	if pr.Draft || (pr.State != "" && !strings.EqualFold(pr.State, "open")) {
		return false
	}
	if !github.IsDependencyBotAuthor(pr.Author) {
		return false
	}
	if escalation.HasNeedsHumanLabel(pr.Labels) || github.HasHoldLabel(pr.Labels) || hasLabel(pr.Labels, "do-not-merge") {
		return false
	}
	return true
}

// renovateRebasesNever reports whether a PR body carries Renovate's
// `rebaseWhen: never` policy line.
func renovateRebasesNever(body string) bool {
	return strings.Contains(body, renovateRebaseNeverMarker)
}

// dependencyBotConflictCandidate is a conflicting hand-off candidate.
func dependencyBotConflictCandidate(pr github.PullRequest) bool {
	return dependencyBotHandoffCandidate(pr) && conflictMergeState(pr)
}

// dependencyBotConflictSelected is the immediate conflict hand-off: a
// conflicting Renovate PR whose body says Renovate will not rebase it without
// a person. Every other conflicting candidate waits depBotConflictGrace.
func dependencyBotConflictSelected(pr github.PullRequest, body string) bool {
	return dependencyBotConflictCandidate(pr) && pr.Author == renovateBotAuthor && renovateRebasesNever(body)
}

// dependencyBotConflictComment is the one plain-words comment the sweep posts.
func dependencyBotConflictComment(base string) string {
	target := "the base branch"
	if b := strings.TrimSpace(base); b != "" {
		target = "`" + b + "`"
	}
	return fmt.Sprintf("This Renovate PR conflicts with %s and this repo's Renovate config only rebases when the box is ticked. "+
		"To fix it, tick 'If you want to rebase/retry this PR, check this box' in the description; "+
		"Renovate regenerates the branch on its next run.", target)
}

// runDependencyBotConflictSweep closes hivecommons/hive#11558 and #12379. A
// dependency-bot PR is outside the fix-loop escalation sweep
// (isHiveAgentAuthor excludes dependency bots) and the hive never pushes to bot
// branches, so a bot PR stuck on something only a person can clear had
// nobody saying so. Per pass this deterministic sweep hands such a PR to a
// person with one comment naming the action and needs-human:
//   - a conflict: at once for a Renovate `rebaseWhen: never` PR, otherwise
//     once it has conflicted past depBotConflictGrace;
//   - a failing required check that stayed red on the same head past
//     depBotRedCIGrace (the PR stays out of the fix loop); on a trusted-bot
//     head triaged as transient, only once the hive's one re-run of it
//     failed again or re-ran nothing (dependency_bot_transient_rerun.go);
//     with auto_merge.dependency_bot_adopt on, a trusted-bot head the review
//     swarm asked to change is instead given to the hive's adoption path,
//     once per head (dependency_bot_adopt.go); with
//     auto_merge.dependency_bot_red_issue on, a hand-off whose failing checks
//     all pass on the base tip also files one repository issue and names it
//     (dependency_bot_red_issue.go);
//   - a terminal required-check hold the automerge sweep reported (held for
//     approval, never started, never ran);
//   - a red branch the stale-red pass asked the bot to rebase
//     (stale_red_bot_rebase.go) whose head has neither moved nor gone green
//     one window later;
//   - a stranded branch: behind or conflicting past
//     governor.dependency_bot_rebase_after_s while the bot no longer rebases
//     it, one window after a request to the bot through its own mechanism
//     (dependency_bot_rebase_request.go) went unanswered, or as soon as the
//     window passes when that request is not allowed or not safe.
//
// It takes that label back off once the reason is over (see
// depBotHandoffResolved) or the PR closes — only if this sweep is the one
// that added it. It never pushes, rebases, closes or approves; the only
// write besides the hand-off is that one rebase request per head (a ticked
// Renovate rebase/retry box), gated as write-back kind bot_rebase_request.
// A stranded Dependabot PR is handed to a person instead of asked:
// Dependabot refuses comment commands from GitHub Apps.
func runDependencyBotConflictSweep(ctx context.Context, cfg *config.Config, writer forge.IssueWriter, reader depBotPRReader, actionable *github.ActionableResult, logger *slog.Logger) {
	org := ""
	if cfg != nil {
		org = cfg.Project.Org
	}
	adopt := depBotAdoptPolicyFromConfig(cfg, reader, logger)
	redIssue := depBotRedIssuePolicyFromConfig(cfg, reader, logger)
	sweepDependencyBotHandoffs(ctx, getDepBotConflictStore(), org, cfg.DependencyBotRebaseAfter(), adopt, redIssue, writer, reader, actionable, time.Now, logger)
}

// sweepDependencyBotConflicts is the sweep with auto_merge.dependency_bot_adopt
// off.
func sweepDependencyBotConflicts(
	ctx context.Context,
	store *depBotConflictStore,
	org string,
	rebaseAfter time.Duration,
	writer forge.IssueWriter,
	reader depBotPRReader,
	actionable *github.ActionableResult,
	now func() time.Time,
	logger *slog.Logger,
) {
	sweepDependencyBotConflictsWith(ctx, store, org, rebaseAfter, depBotAdoptPolicy{}, writer, reader, actionable, now, logger)
}

func sweepDependencyBotConflictsWith(
	ctx context.Context,
	store *depBotConflictStore,
	org string,
	rebaseAfter time.Duration,
	adopt depBotAdoptPolicy,
	writer forge.IssueWriter,
	reader depBotPRReader,
	actionable *github.ActionableResult,
	now func() time.Time,
	logger *slog.Logger,
) {
	sweepDependencyBotHandoffs(ctx, store, org, rebaseAfter, adopt, depBotRedIssuePolicy{}, writer, reader, actionable, now, logger)
}

// sweepDependencyBotHandoffs is the sweep with both opt-in policies; the
// zero depBotRedIssuePolicy is auto_merge.dependency_bot_red_issue off.
func sweepDependencyBotHandoffs(
	ctx context.Context,
	store *depBotConflictStore,
	org string,
	rebaseAfter time.Duration,
	adopt depBotAdoptPolicy,
	redIssue depBotRedIssuePolicy,
	writer forge.IssueWriter,
	reader depBotPRReader,
	actionable *github.ActionableResult,
	now func() time.Time,
	logger *slog.Logger,
) {
	if store == nil || writer == nil || reader == nil || actionable == nil {
		return
	}
	qualify := func(repo string) string {
		if !strings.Contains(repo, "/") && org != "" {
			return org + "/" + repo
		}
		return repo
	}

	seen := map[string]github.PullRequest{}
	for _, pr := range actionable.PRs.Items {
		seen[escalation.Key(qualify(pr.Repo), pr.Number)] = pr
	}
	for _, pr := range actionable.PRs.Held {
		key := escalation.Key(qualify(pr.Repo), pr.Number)
		if _, ok := seen[key]; !ok {
			seen[key] = pr
		}
	}

	issues := newDepBotRedIssuePass(redIssue, seen)
	undoDependencyBotConflicts(ctx, store, writer, reader, seen, issues.states, logger)
	issues.noteDependencyBotRedIssues(ctx, store, reader, seen, logger)
	issues.noteRedHeads(store, seen, now())

	if rebaseAfter <= 0 {
		rebaseAfter = config.DefaultDependencyBotRebaseAfterS * time.Second
	}
	stranded := depBotRebaseCheck{store: store, reader: reader, window: rebaseAfter, now: now(), logger: logger, queueRejectedBehind: depBotQueueRejectedBehindFor(reader)}
	store.pruneRebase(seen)
	store.pruneAdopt(seen)

	waiting := map[string]bool{}
	defer store.pruneObservations(waiting)
	// withheldNow are the PRs whose hand-off the write-back gate withheld
	// this pass (or whose answer was unknown); every other PR leaves the
	// withheld ledger once the pass is over.
	withheldNow := map[string]bool{}
	for _, pr := range actionable.PRs.Items {
		if pr.HeadSHA == "" {
			continue
		}
		botAuthor := dependencyBotHandoffCandidate(pr)
		if !botAuthor && !dependencyBotBranchCandidate(pr) {
			// Parked by this sweep's own red-CI hand-off for an earlier
			// head and red again: auto_merge.dependency_bot_red_issue may
			// still file for the newer head (no second hand-off).
			if issues.on() {
				repo := qualify(pr.Repo)
				key := escalation.Key(repo, pr.Number)
				if issues.fileForParkedHead(ctx, store, repo, key, pr, now(), logger) {
					waiting[key] = true
				}
			}
			continue
		}
		repo := qualify(pr.Repo)
		key := escalation.Key(repo, pr.Number)
		heldReason, reason, ok := "", "", false
		if botAuthor {
			heldReason = store.heldReason(key, pr.HeadSHA)
			reason, ok = dependencyBotHandoffReason(pr, heldReason)
		}
		// A stranded branch (the bot stopped rebasing it) is asked about
		// before any conflict or red-CI hand-off: holdHandoff keeps that
		// comment back (its grace clock still runs) while a rebase request is
		// due or pending, so the PR never gets the request and a person's
		// comment at once.
		holdHandoff := false
		if heldReason == "" {
			switch stranded.step(ctx, repo, key, pr) {
			case depBotStrandedHandoff:
				reason, ok = depBotHandoffStranded, true
			case depBotStrandedStaleRedHandoff:
				reason, ok = depBotHandoffStaleRed, true
			case depBotStrandedHold:
				holdHandoff = true
				waiting[key] = true
			}
		}
		if !ok {
			if botAuthor && heldReason == "" && depBotTransientRerunRunning(dbrLedger(), repo, pr) {
				// The hive re-ran this head's failed jobs and CI is running
				// again: keep the red-CI grace clock, so a head that fails
				// again is handed off without a fresh grace period.
				waiting[key] = true
			}
			continue
		}
		if rec, ok := store.get(key); ok && rec.HeadSHA == pr.HeadSHA && rec.Reason == reason {
			if !rec.LabelApplied {
				// The comment for this head is already on the PR. Retry the
				// LABEL ONLY: a failed AddLabels on an earlier pass, or the
				// same head stuck again after an undo.
				applyDepBotConflictLabel(ctx, store, writer, reader, repo, pr.Number, key, logger)
			}
			continue
		}
		var comment string
		// redIssueDue: the red-CI hand-off is about to be posted with no
		// adoption, so auto_merge.dependency_bot_red_issue may file the
		// repository issue and name it in the comment.
		redIssueDue := false
		var redIssueRerun depBotTransientRerun
		switch reason {
		case depBotHandoffHeld:
			comment = dependencyBotHeldCheckComment(pr.Author, heldReason)
		case depBotHandoffConflict:
			if holdHandoff {
				// A rebase request is due or pending: keep the grace clock
				// running, post nothing yet.
				waiting[key] = true
				store.observe(key, pr.HeadSHA, reason, now())
				continue
			}
			if pr.Author == renovateBotAuthor && !store.lacksMarker(key, pr.HeadSHA) {
				body, err := reader.GetPRBody(ctx, repo, pr.Number)
				if err != nil {
					logger.Warn("dependency-bot conflict sweep: PR body fetch failed; will retry next pass",
						"repo", repo, "pr", pr.Number, "error", err)
					waiting[key] = true
					continue
				}
				if dependencyBotConflictSelected(pr, body) {
					comment = dependencyBotConflictComment(pr.BaseRef)
				} else {
					store.rememberNoMarker(key, pr.HeadSHA)
				}
			}
			if comment == "" {
				waiting[key] = true
				if now().Sub(store.observe(key, pr.HeadSHA, reason, now())) < depBotConflictGrace {
					continue
				}
				comment = dependencyBotWaitedConflictComment(pr.Author, pr.BaseRef)
			}
		case depBotHandoffRedCI:
			waiting[key] = true
			// A trusted-bot head triaged as transient waits for the hive's
			// one re-run (rerunTransientTriagedPRs, later in this cycle);
			// the comment then says whether it ran and failed again or was
			// not allowed.
			rerun := depBotTransientRerunFor(dbrLedger(), repo, pr)
			red := now().Sub(store.observe(key, pr.HeadSHA, reason, now()))
			var owed time.Duration
			if rerun.State == depBotRerunOwed {
				owed = now().Sub(store.rerunOwedSince(key, pr.HeadSHA, now()))
			}
			if red < depBotRedCIGrace || holdHandoff || rerun.holdsHandoff(red, owed) {
				continue
			}
			if requestDependencyBotAdoption(ctx, adopt, store, writer, reader, repo, key, pr, now(), logger) {
				// The hive's adoption path owns this head now (or the
				// label write just failed: the hand-off follows next pass).
				continue
			}
			comment = dependencyBotRedCIComment(pr, rerun)
			redIssueDue, redIssueRerun = true, rerun
		case depBotHandoffStranded:
			st, _ := store.rebaseState(key)
			facts, known := store.branchFactsFor(key, pr.HeadSHA)
			comment = dependencyBotStrandedComment(pr, st, facts, known, rebaseAfter)
		case depBotHandoffStaleRed:
			st, _ := store.rebaseState(key)
			comment = dependencyBotStaleRedComment(pr, st, rebaseAfter)
		}
		allowed, withheld := depBotHandoffAllowed(ctx, reader, repo, pr, comment, logger)
		if withheld {
			withheldNow[strings.ToLower(key)] = true
		}
		if !allowed {
			continue
		}
		if redIssueDue {
			// Never holds the hand-off: anything the filer cannot prove,
			// or a spent per-pass budget, posts it without the issue.
			out := issues.issueFor(ctx, store, repo, key, pr, redIssueRerun, now(), logger)
			if out.Number > 0 && out.Line != "" {
				comment += "\n\n" + out.Line
			}
			if issues.on() {
				if out.Retry {
					// Only a temporary answer (budget, a failed call):
					// the parked-head path tries this head again once it
					// is handed off, within the head's attempts.
					retryRedHead(store, repo, key, pr, out, logger)
				} else if store.redHeadPending(key, pr.HeadSHA) {
					store.markRedHeadJudged(key, pr.HeadSHA)
				} else {
					// Final under these rules: only a newer rules
					// version judges the head again
					// (reopenRedHeadForRules).
					store.markRedHeadRules(key, pr.HeadSHA)
				}
			}
		}
		if err := writer.CreateIssueComment(ctx, repo, pr.Number, comment); err != nil { // writeback:gated
			logger.Warn("dependency-bot hand-off comment failed; will retry next pass",
				"repo", repo, "pr", pr.Number, "reason", depBotHandoffLogReason(reason), "error", err)
			continue
		}
		store.markCommented(key, pr.HeadSHA, reason, now())
		delete(waiting, key)
		applyDepBotConflictLabel(ctx, store, writer, reader, repo, pr.Number, key, logger)
		logger.Info("stuck dependency-bot PR handed to a human",
			"repo", repo, "pr", pr.Number, "head", pr.HeadSHA, "reason", depBotHandoffLogReason(reason))
	}
	// The loop reaches every listed PR, so a PR it did not find withheld
	// has left the hand-off (handed off, green again, inside its grace,
	// closed or held) and leaves the ledger with it.
	writebackWithheldLedger().Retain(writeback.WithheldStepHandoff, func(repo string, number int) bool {
		return withheldNow[strings.ToLower(escalation.Key(repo, number))]
	})
}

func depBotHandoffLogReason(reason string) string {
	if reason == depBotHandoffConflict {
		return "conflict"
	}
	return reason
}

func applyDepBotConflictLabel(ctx context.Context, store *depBotConflictStore, writer forge.IssueWriter, reader depBotPRReader, repo string, number int, key string, logger *slog.Logger) {
	if !depBotWritebackAllowed(ctx, reader, repo, number, writeback.KindStageLabel, escalation.NeedsHumanLabel, logger) {
		return
	}
	if err := writer.AddLabels(ctx, repo, number, []string{escalation.NeedsHumanLabel}); err != nil { // writeback:gated
		logger.Warn("dependency-bot conflict label failed; will retry next pass",
			"repo", repo, "pr", number, "error", err)
		return
	}
	store.setLabelApplied(key, true)
}

// undoDependencyBotConflicts takes needs-human back off PRs this sweep
// labeled once their hand-off reason is over or they close, following unparkEscalatedPR:
// a failed removal is retried next pass, and a label this sweep did not add
// is never touched.
//
// states, when not nil, receives every PR state it read this pass, so the
// red-issue lifecycle (dependency_bot_red_issue.go) need not read it again.
func undoDependencyBotConflicts(ctx context.Context, store *depBotConflictStore, writer forge.IssueWriter, reader depBotPRReader, seen map[string]github.PullRequest, states map[string]github.PRState, logger *slog.Logger) {
	for _, key := range store.keys() {
		rec, ok := store.get(key)
		if !ok {
			continue
		}
		repo, number, ok := splitEscalationKey(key)
		if !ok {
			store.forget(key)
			continue
		}
		closed := false
		if pr, visible := seen[key]; visible {
			if !depBotHandoffResolved(rec, pr) {
				continue
			}
			if !rec.LabelApplied {
				continue
			}
			if !escalation.HasNeedsHumanLabel(pr.Labels) {
				// Someone already took it off; nothing left to undo.
				store.setLabelApplied(key, false)
				continue
			}
		} else {
			st, err := reader.GetPRState(ctx, repo, number)
			if err == nil && states != nil {
				states[key] = st
			}
			if err != nil || !strings.EqualFold(st.State, "closed") {
				// Still open (draft, exempt, or a partial enumeration) or
				// unknown: keep the record and look again next pass.
				continue
			}
			closed = true
			if !rec.LabelApplied {
				store.forget(key)
				continue
			}
		}
		if !removeDepBotConflictLabel(ctx, writer, reader, repo, number, logger) {
			continue
		}
		if closed {
			store.forget(key)
		} else {
			// Keep the record: the comment for this head stays the only one.
			store.setLabelApplied(key, false)
		}
		logger.Info("dependency-bot hand-off resolved; needs-human removed",
			"repo", repo, "pr", number, "reason", depBotHandoffLogReason(rec.Reason), "closed", closed)
	}
}

// depBotConflictResolved reports that GitHub has computed a merge state for
// the PR and it is not a conflict. An unknown state is not evidence of a
// rebase, so it never triggers the undo.
func depBotConflictResolved(pr github.PullRequest) bool {
	state := strings.ToLower(strings.TrimSpace(pr.MergeableState))
	if state == "" || state == "unknown" {
		return false
	}
	return !conflictMergeState(pr)
}

func removeDepBotConflictLabel(ctx context.Context, writer forge.IssueWriter, reader depBotPRReader, repo string, number int, logger *slog.Logger) bool {
	remover, ok := writer.(labelRemover)
	if !ok {
		logger.Warn("cannot remove dependency-bot conflict label: forge writer cannot remove labels",
			"repo", repo, "pr", number)
		return false
	}
	if !depBotWritebackAllowed(ctx, reader, repo, number, writeback.KindStageLabel, escalation.NeedsHumanLabel, logger) {
		return false
	}
	if err := remover.RemoveLabel(ctx, repo, number, escalation.NeedsHumanLabel); err != nil { // writeback:gated
		logger.Warn("dependency-bot conflict label removal failed; will retry next pass",
			"repo", repo, "pr", number, "error", err)
		return false
	}
	return true
}

func depBotWritebackAllowed(ctx context.Context, reader depBotPRReader, repo string, number int, kind writeback.Kind, preview string, logger *slog.Logger) bool {
	d, _, _, known := depBotWritebackDecision(ctx, reader, repo, number, kind, preview, logger)
	return known && d.Allowed
}

// depBotWritebackDecision is the write-back gate's answer for kind on
// repo#number, with the repo's opt-in labels and, for a refusal, whether
// one of them would lift it at the repo's level (Gate.OptInWouldLift);
// known is false when the target could not be read (no write then). A
// reader that is not the hive's client has no gate, which allows.
func depBotWritebackDecision(ctx context.Context, reader depBotPRReader, repo string, number int, kind writeback.Kind, preview string, logger *slog.Logger) (d writeback.Decision, optIn []string, lifts, known bool) {
	client, ok := reader.(*github.Client)
	if !ok {
		return writeback.Decision{Allowed: true, Reason: writeback.ReasonNoGate}, nil, false, true
	}
	item, err := client.WritebackItemForNumber(ctx, repo, number)
	if err != nil {
		logger.Warn("dependency-bot hand-off: writeback target lookup failed", "repo", repo, "pr", number, "error", err)
		return writeback.Decision{}, nil, false, false
	}
	d = client.WritebackAllowed(repo, item, kind, preview)
	gate := client.WritebackGate()
	if !d.Allowed {
		logger.Info("dependency-bot hand-off withheld by write-back gate", "repo", repo, "pr", number, "reason", d.Reason)
		lifts = gate.OptInWouldLift(repo, item, kind, d)
	}
	return d, gate.OptInLabelsFor(repo), lifts, true
}

// depBotHandoffAllowed is the gate's answer for the hand-off comment on a
// PR whose grace has run out. A refusal is also noted in the withheld
// ledger (writeback.WithheldStepHandoff, for this head), so the dashboard
// puts the PR on a person's turn: with the hand-off withheld nothing else
// labels it needs-human, and the hive neither moves it nor tells anyone.
// The ledger keeps only a refusal the opt-in label would lift. An allowed
// hand-off forgets the note. keep is true when the PR stays in the ledger
// this pass: it was withheld, or the answer is unknown (the target read
// failed), which keeps an earlier note rather than dropping it for one
// pass. Nothing is written to GitHub here.
func depBotHandoffAllowed(ctx context.Context, reader depBotPRReader, repo string, pr github.PullRequest, comment string, logger *slog.Logger) (allowed, keep bool) {
	d, optIn, lifts, known := depBotWritebackDecision(ctx, reader, repo, pr.Number, writeback.KindNeedsDecisionComment, comment, logger)
	ledger := writebackWithheldLedger()
	switch {
	case !known:
		return false, true
	case d.Allowed:
		ledger.Forget(repo, pr.Number, writeback.WithheldStepHandoff)
		return true, false
	}
	ledger.Note(writeback.Withheld{
		Repo: repo, Number: pr.Number, Step: writeback.WithheldStepHandoff, Head: pr.HeadSHA,
		Kind: writeback.KindNeedsDecisionComment, Reason: d.Reason, Detail: d.Detail, OptInLabels: optIn, OptInLifts: lifts,
	})
	return false, true
}

// splitEscalationKey inverts escalation.Key ("owner/repo#number").
func splitEscalationKey(key string) (string, int, bool) {
	i := strings.LastIndex(key, "#")
	if i <= 0 || i == len(key)-1 {
		return "", 0, false
	}
	n, err := strconv.Atoi(key[i+1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return key[:i], n, true
}
