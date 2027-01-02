package dashboard

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The post-merge follow (hivecommons/hive#28725): the live half of "the
// hive reads it while it runs". A merged pull request of a repository
// bound to a model with post-merge pipelines keeps being read — its
// Main CI, release and deploy runs, GitHub Actions and Tekton alike —
// until their evidence says green or the follow window passes. The facts
// land on the tracker's merged lists (`post_merge` on each entry), which
// is the hook the merged row's column strip reads (#28698): a green
// observation is the only thing that marks a merged item's post-merge
// columns done.
//
// The follow is bounded on every axis the issue names:
//
//   - how long: stageTrackerPostMergeFollowWindow after the merge, the
//     same window as merged_24h, so a fact is only followed while some
//     surface can still name the pull request;
//   - how many: stageTrackerPostMergeFollowMax pull requests per refresh,
//     across every bound repository, newest merged first — a pull request
//     whose snapshot read fails still spends one of them, so the cap
//     bounds forge reads, not facts;
//   - how often: one refresh at most every stageTrackerPostMergeRefresh,
//     kicked in the background so a payload build never waits on a forge
//     read, and a pull request whose status already reads green is not
//     read again — the follow reached its done state.
//
// Evidence that is missing or cannot be read leaves the item where it is:
// a failed observation is recorded as unknown with its reason, never as
// passed. This step only watches; it builds, promotes, releases and
// deploys nothing.

const (
	// stageTrackerPostMergeFollowWindow bounds how long a merged pull
	// request is followed. It matches the merged_24h list so a followed
	// item is one the board can still name.
	stageTrackerPostMergeFollowWindow = 24 * time.Hour
	// stageTrackerPostMergeFollowMax caps how many merged pull requests
	// one refresh observes, across every bound repository, so the follow
	// costs a bounded number of forge reads per refresh. Every snapshot
	// read spends one, succeeded or not.
	stageTrackerPostMergeFollowMax = 15
	// stageTrackerPostMergeRefresh is how often the follow re-reads the
	// post-merge runs of the pull requests it still follows.
	stageTrackerPostMergeRefresh = 5 * time.Minute
	// stageTrackerPostMergeTimeout bounds one refresh's forge reads.
	stageTrackerPostMergeTimeout = 90 * time.Second
)

// StageTrackerPostMerge is one merged pull request's followed post-merge
// pipeline status, as the tracker's merged lists carry it.
type StageTrackerPostMerge struct {
	// Status is the pipeline.status fact: green | red | running | unknown.
	Status string `json:"status"`
	// Column is the post-merge column that decided Status ("" when every
	// column succeeded).
	Column string `json:"column,omitempty"`
	// Reason says why Status is not green.
	Reason string `json:"reason,omitempty"`
	// ObservedAt is when the follow read this.
	ObservedAt time.Time `json:"observed_at"`
	// FollowedUntil is when the hive stops looking: the merge time plus
	// the follow window. What the row says when it passes is the board's
	// half (#28657).
	FollowedUntil time.Time `json:"followed_until"`
}

// postMergeFollowRuntime is the Server's follow state between tracker
// builds: the facts of the last completed refresh and when it ran.
type postMergeFollowRuntime struct {
	mu sync.Mutex
	// observed maps "owner/repo#number" (lower case) to its facts.
	observed map[string]*StageTrackerPostMerge
	// at is when the last refresh completed (zero: never).
	at time.Time
	// inflight is set while a background refresh runs.
	inflight bool
}

// stageTrackerPostMergeKey is the follow's key for a pull request.
func stageTrackerPostMergeKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// stageTrackerPostMergeFacts returns the followed post-merge facts the
// tracker build should attach, and kicks a background refresh when the
// last one is stale. It never blocks: a cold dashboard serves no facts
// until the first refresh completes and the next build picks them up.
func (s *Server) stageTrackerPostMergeFacts(now time.Time) map[string]*StageTrackerPostMerge {
	r := &s.postMergeFollow
	r.mu.Lock()
	facts, at, inflight := r.observed, r.at, r.inflight
	stale := !inflight && (at.IsZero() || now.Sub(at) >= stageTrackerPostMergeRefresh)
	if stale {
		r.inflight = true
	}
	r.mu.Unlock()
	if stale {
		// The refresh outlives this build's goroutine, and the server's
		// fields may be reassigned under it (a test wiring a fresh
		// Dependencies, a config reload), so it must not read them while
		// it runs. Everything the pass needs is captured here, in the
		// spawning goroutine, where the build's program order still
		// covers it; the ledger is safe to hold because mergedLedger
		// builds it once under sync.Once and guards its own state.
		deps, ledger := s.deps, s.mergedLedger()
		go s.stageTrackerPostMergeRefresh(now, deps, ledger)
	}
	return facts
}

// stageTrackerPostMergeRefresh runs one bounded follow pass and installs
// its facts as the runtime's current observation.
func (s *Server) stageTrackerPostMergeRefresh(now time.Time, deps *Dependencies, ledger *MergedLedger) {
	r := &s.postMergeFollow
	defer func() {
		r.mu.Lock()
		r.at = now
		r.inflight = false
		r.mu.Unlock()
	}()
	facts := s.stageTrackerPostMergeObserve(context.Background(), now, deps, ledger)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observed = facts
}

// stageTrackerPostMergeObserve is one follow pass: the merged pull
// requests of every repository bound to a model with post-merge
// pipelines, newest first, within the follow window and the per-refresh
// cap. It works from the deps and ledger handed to it rather than the
// server's fields — the background refresh calls it after the build
// that spawned it has moved on (see stageTrackerPostMergeFacts) — and
// reads the follow runtime only for the prior facts it keeps, under
// its mutex.
func (s *Server) stageTrackerPostMergeObserve(ctx context.Context, now time.Time, deps *Dependencies, ledger *MergedLedger) map[string]*StageTrackerPostMerge {
	if deps == nil || deps.Config == nil || deps.WorkflowStore == nil ||
		deps.WorkflowPostMerge == nil || deps.WorkflowItemSnapshot == nil {
		return nil
	}
	cfg := deps.Config
	if !cfg.Workflow.IsEnabled() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, stageTrackerPostMergeTimeout)
	defer cancel()

	// The merged pull requests to follow, newest first, grouped by the
	// repository's bound model. A repository whose bound model declares
	// no post-merge pipelines ends at merge: nothing to follow.
	var prior map[string]*StageTrackerPostMerge
	r := &s.postMergeFollow
	r.mu.Lock()
	prior = r.observed
	r.mu.Unlock()

	byRepo := map[string][]MergedLedgerEntry{}
	models := map[string]*workflowmodel.Model{}
	var repoOrder []string
	for _, e := range ledger.Since(now.Add(-stageTrackerPostMergeFollowWindow), now) {
		b, ok := cfg.WorkflowBindingFor(e.Repo)
		if !ok {
			continue
		}
		repo := config.QualifyRepo(cfg.Project.Org, e.Repo)
		if _, seen := byRepo[repo]; !seen {
			m, _, err := deps.WorkflowStore.Get(b.Name, b.Version)
			if err != nil || !stageTrackerPostMergeDeclared(m) {
				continue
			}
			repoOrder = append(repoOrder, repo)
			models[repo] = m
		}
		byRepo[repo] = append(byRepo[repo], e)
	}

	facts := map[string]*StageTrackerPostMerge{}
	followed := 0
	for _, repo := range repoOrder {
		entries := byRepo[repo]
		if followed >= stageTrackerPostMergeFollowMax {
			break
		}
		m := models[repo]

		mergedAt := map[int]time.Time{}
		var prs []workflowmodel.MergedPR
		defaultBranch := ""
		// spent counts the snapshot reads this repository's pass has
		// spent, succeeded or not: the per-refresh cap bounds forge
		// reads, not facts, so a repository whose reads all fail cannot
		// spend one per merged pull request in the window.
		spent := 0
		for _, e := range entries {
			if followed+spent >= stageTrackerPostMergeFollowMax {
				break
			}
			key := stageTrackerPostMergeKey(repo, e.Number)
			mergedAt[e.Number] = e.MergedAt
			// A pull request the follow already read as green has
			// reached its done state: keep the fact, read nothing.
			if f := prior[key]; f != nil && f.Status == workflowmodel.PostMergeGreen {
				facts[key] = f
				continue
			}
			spent++
			snap, err := deps.WorkflowItemSnapshot(ctx, repo, e.Number)
			if err != nil || snap.MergeCommitSHA == "" || snap.DefaultBranch == "" {
				// Missing evidence leaves the item where it is; the row
				// says unknown with the reason, never passed.
				facts[key] = &StageTrackerPostMerge{
					Status:        workflowmodel.PostMergeUnknown,
					Reason:        "the merge commit or default branch could not be read",
					ObservedAt:    now,
					FollowedUntil: stageTrackerPostMergeUntil(e.MergedAt, now),
				}
				continue
			}
			if defaultBranch == "" {
				defaultBranch = snap.DefaultBranch
			}
			prs = append(prs, workflowmodel.MergedPR{Number: e.Number, MergeCommit: snap.MergeCommitSHA})
		}
		followed += spent
		if len(prs) == 0 || defaultBranch == "" {
			continue
		}
		got, err := deps.WorkflowPostMerge(ctx, repo, m, defaultBranch, prs)
		if err != nil {
			// A failed read is recorded, never guessed around: every
			// followed pull request of this repository reads unknown.
			for _, pr := range prs {
				facts[stageTrackerPostMergeKey(repo, pr.Number)] = &StageTrackerPostMerge{
					Status:        workflowmodel.PostMergeUnknown,
					Reason:        "observing the post-merge runs failed: " + err.Error(),
					ObservedAt:    now,
					FollowedUntil: stageTrackerPostMergeUntil(mergedAt[pr.Number], now),
				}
			}
			continue
		}
		for _, pr := range prs {
			f := &StageTrackerPostMerge{
				Status:        workflowmodel.PostMergeUnknown,
				Reason:        "no post-merge observation was reported",
				ObservedAt:    now,
				FollowedUntil: stageTrackerPostMergeUntil(mergedAt[pr.Number], now),
			}
			if got != nil && got[pr.Number] != nil {
				f.Status, f.Column, f.Reason = got[pr.Number].Status, got[pr.Number].Column, got[pr.Number].Reason
			}
			facts[stageTrackerPostMergeKey(repo, pr.Number)] = f
		}
	}
	return facts
}

// stageTrackerPostMergeUntil is when the follow stops looking for one
// pull request: its merge time plus the follow window — the observation
// time when the merge time is unknown — so no failure path extends the
// window past the merge it follows.
func stageTrackerPostMergeUntil(mergedAt, now time.Time) time.Time {
	if !mergedAt.IsZero() {
		return mergedAt.Add(stageTrackerPostMergeFollowWindow)
	}
	return now.Add(stageTrackerPostMergeFollowWindow)
}

// stageTrackerPostMergeDeclared reports whether the model declares
// anything to read after merge: a post-merge state binding a pipeline
// whose runs an observer can list (a GitHub Actions workflow file or a
// Tekton pipeline with a tektonRuns block). hive-default binds none, so
// an unbound repository is never followed.
func stageTrackerPostMergeDeclared(m *workflowmodel.Model) bool {
	if m == nil {
		return false
	}
	for _, s := range m.Spec.States {
		if s.Origin != workflowmodel.OriginIngested || s.ID == workflowmodel.StateCI || len(s.Pipelines) == 0 {
			continue
		}
		for _, id := range s.Pipelines {
			p := m.Pipeline(id)
			if p == nil {
				continue
			}
			if p.System == workflowmodel.SystemGitHubActions && strings.TrimSpace(p.Path) != "" {
				return true
			}
			if p.System == workflowmodel.SystemTekton && p.TektonRuns != nil {
				return true
			}
		}
	}
	return false
}

// stageTrackerAttachPostMerge fills the merged lists' post_merge facts
// from the follow (buildStageTracker).
func stageTrackerAttachPostMerge(list []StageTrackerMerged, facts map[string]*StageTrackerPostMerge) {
	if len(facts) == 0 {
		return
	}
	for i := range list {
		if f, ok := facts[stageTrackerPostMergeKey(list[i].Repo, list[i].Number)]; ok {
			list[i].PostMerge = f
		}
	}
}
