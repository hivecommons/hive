package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	// workFlowCacheMax bounds the answers kept, one per selection.
	workFlowCacheMax = 64
	// workFlowMaxRepos bounds the repositories one request may name.
	workFlowMaxRepos = 100
)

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

// workFlowQuery is one validated selection.
type workFlowQuery struct {
	Hours    int // 0 for a picked range
	From, To time.Time
	Repos    []string
	Compare  bool
	People   []string
	As       []string
	RFC      string
}

func (q workFlowQuery) id() string {
	return fmt.Sprintf("%d %d %d %t %s %s %s %s", q.Hours, q.From.Unix(), q.To.Unix(), q.Compare, strings.ToLower(strings.Join(q.Repos, ",")),
		strings.Join(q.People, ","), strings.Join(q.As, ","), q.RFC)
}

// registerWorkFlowRoutes registers the "Where the work went" chart and lets
// the metrics collector keep the facts it needs for longer than their own
// records do.
func (s *Server) registerWorkFlowRoutes() {
	s.mux.HandleFunc("GET /api/work-flow", s.handleWorkFlow)
	s.mux.HandleFunc("GET /api/work-flow/items", s.handleWorkFlowItems)
	s.mux.HandleFunc("GET /api/flow-charts", s.handleFlowCharts)
	s.mux.HandleFunc("GET /api/clankers/scale-history", s.flow.agentScale.ServeHTTP)
	s.mux.HandleFunc("GET /api/stage-tracker/flow", flowFilterHandler(s))
	s.mux.HandleFunc("PUT /api/stage-tracker/flow", flowFilterHandler(s))
	s.mux.HandleFunc("POST /api/stage-tracker/flow/base-red/start-fix", s.handleFlowBaseRedStartFix)
	if s.deps == nil || s.deps.MetricsCollector == nil {
		return
	}
	s.deps.MetricsCollector.SetIssueJourneyProvider(func() issueJourney {
		in := s.workFlowWork(time.Now().UTC())
		hands := newWorkFlowHands(in)
		return func(a ghpkg.IssueActivity) issueStamp {
			a.Repo = in.Qualify(a.Repo)
			return workFlowJourney(a, in, hands)
		}
	})
}

// parseWorkFlowQuery reads repo= and person= (repeatable), as=, rfc=,
// compare=1 and either hours= or
// from=/to= (parseEvidenceWindow's rules, so the section has one meaning of a
// picked range: from is included, a date-only to is included as a whole UTC
// day, an instant to is not).
func parseWorkFlowQuery(q url.Values, windows []int, now time.Time) (workFlowQuery, error) {
	out := workFlowQuery{Hours: windows[0], Compare: q.Get("compare") == "1"}
	if strings.TrimSpace(q.Get("from")) != "" || strings.TrimSpace(q.Get("to")) != "" {
		win, err := parseEvidenceWindow(q, now.Truncate(time.Hour))
		if err != nil {
			return out, err
		}
		if win.To.Sub(win.From) > config.WorkFlowMaxRangeDays*24*time.Hour {
			return out, fmt.Errorf("range must not exceed %d days", config.WorkFlowMaxRangeDays)
		}
		out.Hours, out.From, out.To = 0, win.From, win.To
	} else if raw := strings.TrimSpace(q.Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || !slices.Contains(windows, n) {
			return out, errors.New("hours must be one of the windows in dashboard.work_flow.windows_h")
		}
		out.Hours = n
	}
	for _, repo := range q["repo"] {
		if repo = strings.TrimSpace(repo); repo == "" {
			continue
		}
		if !validPRThroughputRepo(repo) {
			return out, errors.New("repo must be owner/name")
		}
		if !slices.ContainsFunc(out.Repos, func(r string) bool { return strings.EqualFold(r, repo) }) {
			out.Repos = append(out.Repos, repo)
		}
	}
	if len(out.Repos) > workFlowMaxRepos {
		return out, fmt.Errorf("at most %d repositories", workFlowMaxRepos)
	}
	slices.SortFunc(out.Repos, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	var err error
	if out.People, out.As, err = parseWorkFlowPeople(q["person"], q["as"]); err != nil {
		return out, err
	}
	out.RFC, err = parseWorkFlowRFC(q)
	return out, err
}

// workFlowAsked answers the request's selection, or writes the refusal.
func (s *Server) workFlowAsked(w http.ResponseWriter, r *http.Request) (WorkFlow, bool) {
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	windows, now := cfg.WorkFlowWindowHours(), time.Now().UTC()
	q, err := parseWorkFlowQuery(r.URL.Query(), windows, now)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return WorkFlow{}, false
	}
	return s.workFlowFor(r.Context(), q, windows, cfg.WorkFlowCacheTTL(), now), true
}

// handleWorkFlow serves GET /api/work-flow. It reads the hive's own records
// and makes no GitHub request.
func (s *Server) handleWorkFlow(w http.ResponseWriter, r *http.Request) {
	if dto, ok := s.workFlowAsked(w, r); ok {
		jsonResponse(w, dto)
	}
}

// WorkFlowItems is the GET /api/work-flow/items response.
type WorkFlowItems struct {
	// Total is how many issues the band holds; Items the newest of them.
	Total int            `json:"total"`
	Items []WorkFlowItem `json:"items"`
}

// handleWorkFlowItems serves the issues behind one band of the same selection:
// ?band=all|source:<key>|outcome:<key>|stage:<n>:waiting|closed|entered, and
// source=<key> to keep one source's.
func (s *Server) handleWorkFlowItems(w http.ResponseWriter, r *http.Request) {
	dto, ok := s.workFlowAsked(w, r)
	if !ok {
		return
	}
	items, ok := workFlowItemsOf(dto, r.URL.Query().Get("band"), r.URL.Query().Get("source"))
	if !ok {
		jsonError(w, "band must be all, source:<key>, outcome:<key> or stage:<n>:<part>", http.StatusBadRequest)
		return
	}
	jsonResponse(w, WorkFlowItems{Total: len(items), Items: items[:min(len(items), workFlowItemsMax)]})
}

func (s *Server) workFlowFor(ctx context.Context, q workFlowQuery, windows []int, ttl time.Duration, now time.Time) WorkFlow {
	id := q.id()
	s.workFlow.mu.Lock()
	defer s.workFlow.mu.Unlock()
	if c, ok := s.workFlow.byID[id]; ok && now.Sub(c.at) < ttl {
		return c.dto
	}
	in := s.workFlowInputs(ctx, now)
	in.Hours, in.From, in.To, in.Windows, in.Repos, in.Compare = q.Hours, q.From, q.To, windows, q.Repos, q.Compare
	in.People, in.As, in.RFC = q.People, q.As, q.RFC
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
	in := s.workFlowWork(now)
	in.Rollup, in.IsClankerOwner = loadIssueActivityRollup(issueActivityPath), stageTrackerIsClankerOwner()
	if status != nil {
		in.BaseURL = status.GitHubBaseURL
		// Use the last build as it is and ask for the next one behind the
		// answer: right after a start the first build can take minutes, and a
		// chart never waits for it.
		s.stageTrackerCacheMu.Lock()
		in.Board, in.BoardRead = s.stageTrackerCache.items, !s.stageTrackerCache.generatedAt.IsZero()
		s.stageTrackerCacheMu.Unlock()
		go s.stageTrackerPayloadFrom(context.WithoutCancel(ctx), status, now, false, true)
	}
	in.Splits, _ = ghpkg.LoadSplitParents("") // without it GitHub's links remain
	if s.deps != nil {
		in.IsRFC = s.deps.IsRFC
		if s.deps.RFCTitles != nil {
			in.RFCs = s.deps.RFCTitles()
		}
	}
	return in
}

// workFlowWork gathers the records of who did what, for the chart and for the
// stamps the collector keeps.
func (s *Server) workFlowWork(now time.Time) workFlowInputs {
	in := workFlowInputs{Now: now, Qualify: s.mergedRepoQualifier(), Merged: s.mergedLedger().Since(time.Time{}, now)}
	in.Authored, _ = s.prModelsAttributedPRs(s.lastActionableForPRModels())
	in.PRs, in.Stage = s.workFlowHistory()
	return in
}

// workFlowHistory reads the two short-lived records. Both know a repository by
// its full or its short name, depending on how the hive is configured.
func (s *Server) workFlowHistory() (prs func(string, int) (ghpkg.IssueChurn, bool), stage func(string, int) (stagelabels.Record, bool)) {
	if s.deps != nil && s.deps.IssueChurn != nil {
		prs = func(repo string, number int) (ghpkg.IssueChurn, bool) {
			if churn, ok := s.deps.IssueChurn(repo, number); ok {
				return churn, true
			}
			_, short, _ := strings.Cut(repo, "/")
			return s.deps.IssueChurn(short, number)
		}
	}
	if store := s.stageStoreOrShared(); store != nil {
		stage = func(repo string, number int) (stagelabels.Record, bool) {
			if rec, ok := store.Get(stagelabels.Key(repo, number)); ok {
				return rec, true
			}
			_, short, _ := strings.Cut(repo, "/")
			return store.Get(stagelabels.Key(short, number))
		}
	}
	return prs, stage
}
