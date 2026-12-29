package dashboard

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// workFlowCacheMax bounds the answers kept, one per window and repository.
const workFlowCacheMax = 64

type workFlowCached struct {
	at  time.Time
	dto WorkFlow
}

// workFlowCache holds computed charts. The mutex is held while one is
// computed, so several open tabs cost one computation.
type workFlowCache struct {
	mu   sync.Mutex
	byID map[string]workFlowCached
}

// handleWorkFlow serves GET /api/work-flow?hours=N&repo=owner/name. It reads
// the hive's own records and makes no GitHub request.
func (s *Server) handleWorkFlow(w http.ResponseWriter, r *http.Request) {
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	windows := cfg.WorkFlowWindowHours()
	hours := windows[0]
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || !slices.Contains(windows, n) {
			jsonError(w, "hours must be one of the windows in dashboard.work_flow.windows_h", http.StatusBadRequest)
			return
		}
		hours = n
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo != "" && !validPRThroughputRepo(repo) {
		jsonError(w, "repo must be owner/name", http.StatusBadRequest)
		return
	}
	jsonResponse(w, s.workFlowFor(r.Context(), hours, windows, repo, cfg.WorkFlowCacheTTL(), time.Now()))
}

func (s *Server) workFlowFor(ctx context.Context, hours int, windows []int, repo string, ttl time.Duration, now time.Time) WorkFlow {
	id := strconv.Itoa(hours) + " " + strings.ToLower(repo)
	s.workFlow.mu.Lock()
	defer s.workFlow.mu.Unlock()
	if c, ok := s.workFlow.byID[id]; ok && now.Sub(c.at) < ttl {
		return c.dto
	}
	in := s.workFlowInputs(ctx, now)
	in.Hours, in.Windows, in.Repo = hours, windows, repo
	dto := buildWorkFlow(in)
	// An answer that is still warming up is not kept: the next one may be whole.
	if dto.Ready && in.BoardRead {
		if s.workFlow.byID == nil || len(s.workFlow.byID) >= workFlowCacheMax {
			s.workFlow.byID = map[string]workFlowCached{}
		}
		s.workFlow.byID[id] = workFlowCached{at: now, dto: dto}
	}
	return dto
}

func (s *Server) workFlowInputs(ctx context.Context, now time.Time) workFlowInputs {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	in := workFlowInputs{Now: now, Rollup: loadIssueActivityRollup(issueActivityPath), Qualify: s.mergedRepoQualifier(),
		IsClankerOwner: stageTrackerIsClankerOwner(), Merged: s.mergedLedger().Since(time.Time{}, now)}
	if status != nil {
		in.BaseURL = status.GitHubBaseURL
		// Serve the last build when there is one; a chart never waits for it.
		s.stageTrackerPayloadFrom(ctx, status, now, false, true)
		s.stageTrackerCacheMu.Lock()
		in.Board, in.BoardRead = s.stageTrackerCache.items, !s.stageTrackerCache.generatedAt.IsZero()
		s.stageTrackerCacheMu.Unlock()
	}
	in.PRs = func(repo string, number int) (ghpkg.IssueChurn, bool) {
		if s.deps == nil || s.deps.IssueChurn == nil {
			return ghpkg.IssueChurn{}, false
		}
		if churn, ok := s.deps.IssueChurn(repo, number); ok {
			return churn, true
		}
		_, short, _ := strings.Cut(repo, "/")
		return s.deps.IssueChurn(short, number)
	}
	store := s.stageStoreOrShared()
	in.Stage = func(repo string, number int) (stagelabels.Record, bool) {
		if store == nil {
			return stagelabels.Record{}, false
		}
		if rec, ok := store.Get(stagelabels.Key(repo, number)); ok {
			return rec, true
		}
		_, short, _ := strings.Cut(repo, "/")
		return store.Get(stagelabels.Key(short, number))
	}
	return in
}
