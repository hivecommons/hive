package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/hivenews"
	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// Hive News (hivecommons/hive#28901): the daily summary of what was finished
// and what is being worked on. pkg/hivenews builds, dates and stores the
// editions; this file hands it the hive's own records (the merged ledger and
// the stage tracker, which every supported forge feeds) and serves what it
// stored. The one request that reaches a code host is the folder read
// below: the files a merged pull request changed, read once through the
// forge layer's optional ChangedPathsReader by the background publisher and
// kept in the merged ledger (hivecommons/hive#28897) — a request from a
// reader never reaches a code host. A forge without that seam gives no
// folders, and the stories are grouped by issues, labels and titles alone.

// hiveNewsPathsReader is the forge seam changed files are read through; nil
// when the hive has none. Tests replace it.
var hiveNewsPathsReader = func(s *Server) forge.ChangedPathsReader {
	if s == nil || s.deps == nil {
		return nil
	}
	return forge.NewGitHubChangedPathsReader(s.deps.GHClient)
}

const (
	// hiveNewsMaxPathReads bounds the folder reads one edition makes.
	hiveNewsMaxPathReads = 300
	// hiveNewsPathReadTimeout bounds one folder read.
	hiveNewsPathReadTimeout = 20 * time.Second
)

// hiveNewsDir is where the editions are kept; tests point it elsewhere.
var hiveNewsDir = "/data/hive-news"

// hiveNewsSearchLimit caps one search's results (#28899): enough to scan,
// small enough that one broad query cannot flood the page.
const hiveNewsSearchLimit = 50

const (
	// hiveNewsFeedCards is how many cards one page of the Feed has, and
	// hiveNewsFeedMaxCards the most a reader can ask for.
	hiveNewsFeedCards    = 12
	hiveNewsFeedMaxCards = 50
)

// hiveNewsResponse is GET /api/news.
type hiveNewsResponse struct {
	Enabled bool `json:"enabled"`
	// NextAt is when the next edition is due.
	NextAt time.Time `json:"next_at"`
	// Edition is the newest edition that can be read; nil until the first is published.
	Edition *hivenews.Edition `json:"edition"`
	// Archive lists every edition, newest first.
	Archive []hivenews.Summary `json:"archive"`
}

// hiveNewsSearchResponse is GET /api/news/search (#28899).
type hiveNewsSearchResponse struct {
	// Query is the query as it was asked, trimmed.
	Query string `json:"query"`
	// Results are the matching stories, newest edition first; each carries
	// its edition date and story id so it opens the story in its edition.
	Results []hivenews.SearchResult `json:"results"`
}

func hiveNewsSettings(s *Server) hivenews.Settings {
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	return hivenews.Settings{Enabled: cfg.NewsEnabled(), PublishAt: cfg.NewsPublishAt(), Window: cfg.NewsWindow(), Location: time.Local}
}

// registerHiveNewsRoutes serves the stored editions to anyone who may read
// the dashboard: the titles in them are the ones the activity monitor shows
// the same reader.
func registerHiveNewsRoutes(s *Server) {
	store := hivenews.NewStore(hiveNewsDir)
	s.mux.HandleFunc("GET /api/news", func(w http.ResponseWriter, _ *http.Request) {
		set := hiveNewsSettings(s)
		resp := hiveNewsResponse{Enabled: set.Enabled, Archive: []hivenews.Summary{}}
		if set.Enabled {
			resp.NextAt = hivenews.NextDue(time.Now(), set).UTC()
			archive, err := store.Archive()
			if err != nil {
				jsonError(w, "the editions could not be listed", http.StatusInternalServerError)
				return
			}
			resp.Archive = archive
			if e, ok := store.Newest(archive); ok {
				resp.Edition = e.Illustrated()
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, resp)
	})
	s.mux.HandleFunc("GET /api/news/{year}/{month}/{day}", func(w http.ResponseWriter, r *http.Request) {
		if !hiveNewsSettings(s).Enabled {
			jsonError(w, "Hive News is off", http.StatusNotFound)
			return
		}
		e, err := store.Get(r.PathValue("year") + "-" + r.PathValue("month") + "-" + r.PathValue("day"))
		switch {
		case errors.Is(err, hivenews.ErrBadDate):
			jsonError(w, "write the day as /api/news/YYYY/MM/DD", http.StatusBadRequest)
		case errors.Is(err, hivenews.ErrNotFound):
			jsonError(w, "there is no edition for this day", http.StatusNotFound)
		case err != nil:
			s.logger.Warn("hive news: edition not read", "error", err)
			jsonError(w, "this edition could not be read", http.StatusInternalServerError)
		default:
			w.Header().Set("Cache-Control", "no-store")
			jsonResponse(w, e.Illustrated())
		}
	})
	// Search every stored edition (#28899): the same reader who may open an
	// edition may search it, and a story matches when every query term
	// appears somewhere in it. An edition that cannot be read is skipped,
	// not searched, so one damaged file cannot blank the memory.
	s.mux.HandleFunc("GET /api/news/search", func(w http.ResponseWriter, r *http.Request) {
		if !hiveNewsSettings(s).Enabled {
			jsonError(w, "Hive News is off", http.StatusNotFound)
			return
		}
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		results := hivenews.SearchStore(store, query)
		if results == nil {
			results = []hivenews.SearchResult{}
		}
		if len(results) > hiveNewsSearchLimit {
			results = results[:hiveNewsSearchLimit]
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, hiveNewsSearchResponse{Query: query, Results: results})
	})
	s.mux.HandleFunc("GET /api/news/feed", func(w http.ResponseWriter, r *http.Request) {
		set := hiveNewsSettings(s)
		if !set.Enabled {
			jsonError(w, "Hive News is off", http.StatusNotFound)
			return
		}
		feed := hivenews.Feed{
			Store: store, Now: time.Now, Fallback: set.Window,
			Since: func(start time.Time) hivenews.Collected { return recentHiveNews(r.Context(), s, start) },
		}
		page, err := feed.Page(r.URL.Query().Get("after"), boundedQueryInt(r, "limit", hiveNewsFeedCards, hiveNewsFeedMaxCards))
		switch {
		case errors.Is(err, hivenews.ErrBadCursor):
			jsonError(w, "after is not a place in the feed: pass the next value of the page before it", http.StatusBadRequest)
		case err != nil:
			s.logger.Warn("hive news: feed not read", "error", err)
			jsonError(w, "the feed could not be read", http.StatusInternalServerError)
		default:
			w.Header().Set("Cache-Control", "no-store")
			jsonResponse(w, page)
		}
	})
}

// recentHiveNews is what the hive recorded from start until now, for the
// cards of the Feed that are newer than the newest edition
// (hivecommons/hive#28914): merges from the merged ledger, new issues from
// the tracker body as it is. A reader waits for this, so a body that is being
// rebuilt is taken stale; the next look has the rest. It reads only what the
// records already hold — collectHiveNews is called without the folder read,
// which belongs to the background publisher, so a reader's page never
// reaches a code host.
func recentHiveNews(ctx context.Context, s *Server, start time.Time) hivenews.Collected {
	now := time.Now()
	out, ok := collectHiveNews(ctx, s, start, now.Add(time.Minute), false, false)
	if !ok {
		return hivenews.Collected{}
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	body, _, _, _ := s.stageTrackerPayloadFrom(ctx, status, now.UTC(), false, true)
	var tracker struct {
		Items []StageTrackerItem `json:"items"`
	}
	if body == nil || json.Unmarshal(body, &tracker) != nil {
		return out
	}
	public := s.publicRepos()
	for _, it := range tracker.Items {
		if it.Kind != "issue" || it.CreatedAt == nil || it.CreatedAt.Before(start) {
			continue
		}
		// A repository that is listed twice keeps its first entry.
		out.Repos = append(out.Repos, hivenews.Repo{Name: it.Repo, Private: !public.allows(it.Repo)})
		out.Items = append(out.Items, hivenews.Item{Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL, Labels: it.Labels, State: hivenews.StateReported, At: *it.CreatedAt})
	}
	return out
}

// startHiveNews publishes the daily edition until ctx ends. Without a data
// volume there is nowhere to keep one, so nothing is started and the operator
// is told once, rather than the page waiting for an edition that never comes.
func startHiveNews(ctx context.Context, s *Server) {
	if _, err := os.Stat(filepath.Dir(hiveNewsDir)); err != nil {
		if hiveNewsSettings(s).Enabled {
			s.logger.Warn("hive news: no data volume, so no edition is published", "dir", hiveNewsDir, "error", err)
		}
		return
	}
	go hiveNewsPublisher(s).Run(ctx)
}

func hiveNewsPublisher(s *Server) *hivenews.Publisher {
	return &hivenews.Publisher{
		Store:    hivenews.NewStore(hiveNewsDir),
		Settings: func() hivenews.Settings { return hiveNewsSettings(s) },
		Collect: func(ctx context.Context, start, end time.Time, withOpen bool) (hivenews.Collected, bool) {
			return collectHiveNews(ctx, s, start, end, withOpen, true)
		},
		Writer: hiveNewsWriter(s),
		Now:    time.Now,
		Logger: s.logger,
	}
}

// hiveNewsWriter words the stories with the hive's meetings model, charged
// to a daily budget of its own (dashboard.news.model_daily_tokens). The model
// is resolved at each edition; with none, or an agent backend, which is not
// an in-process route, the writer has no model and the plain stories stand.
func hiveNewsWriter(s *Server) func() *hivenews.Writer {
	budget := &hivenews.Budget{}
	return func() *hivenews.Writer {
		if s == nil || s.deps == nil || s.deps.Config == nil {
			return nil
		}
		cfg := s.deps.Config
		budget.Daily = cfg.NewsModelDailyTokens()
		if budget.Daily <= 0 {
			return nil
		}
		llm := cfg.ResolveMeetingsLLM(context.Background())
		mc := meetllm.Config{Timeout: hiveNewsModelTimeout, MaxInFlight: 1}
		switch llm.Backend {
		case config.MeetingsLLMModeOpenAI:
			client, err := meetllm.HTTPClient(llm.CABundle)
			if err != nil {
				return nil
			}
			mc.Endpoint, mc.Model, mc.APIKey = llm.Endpoint, llm.Model, llm.APIKey
			return &hivenews.Writer{Model: hiveNewsModel{cfg: mc, client: client}, Budget: budget}
		case config.MeetingsLLMModeAnthropic:
			mc.Provider, mc.Model, mc.APIKey = meetllm.ProviderAnthropic, llm.Model, llm.AnthropicKey
			return &hivenews.Writer{Model: hiveNewsModel{cfg: mc, client: &http.Client{}}, Budget: budget}
		}
		return nil
	}
}

// hiveNewsModelTimeout bounds one model call.
const hiveNewsModelTimeout = 45 * time.Second

// hiveNewsModel is one model call through meetllm.Complete.
type hiveNewsModel struct {
	cfg    meetllm.Config
	client *http.Client
}

func (m hiveNewsModel) Complete(ctx context.Context, system, prompt string) (string, error) {
	c := m.cfg
	c.System = system
	return meetllm.Complete(ctx, c, m.client, prompt)
}

// collectHiveNews reads the window from the hive's own records: merges from
// the merged ledger, open work from the tracker. Every repository of the
// status snapshot is listed. A repository is private unless publicRepos
// says otherwise, the test the activity monitor's rows use. With folders it
// also fills in the top folders a merged pull request changed through the
// forge layer's ChangedPathsReader — the only read that reaches a code host,
// so it is asked for by the background publisher alone; a reader's page
// (recentHiveNews below) passes false and serves what the ledger holds.
func collectHiveNews(ctx context.Context, s *Server, start, end time.Time, withOpen, folders bool) (hivenews.Collected, bool) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return hivenews.Collected{}, false
	}
	var out hivenews.Collected
	public := s.publicRepos()
	named := map[string]bool{}
	addRepo := func(name string) {
		if name != "" && !named[name] {
			named[name] = true
			out.Repos = append(out.Repos, hivenews.Repo{Name: name, Private: !public.allows(name)})
		}
	}
	for _, repo := range status.Repos {
		addRepo(overviewRepoName(repo))
	}
	var paths forge.ChangedPathsReader
	reads := 0
	if folders {
		paths = hiveNewsPathsReader(s)
	}
	for _, m := range s.mergedLedger().Since(start, end) {
		if !m.MergedAt.Before(end) || s.isTrainPullRequest(m.Repo, m.Number) {
			continue
		}
		addRepo(m.Repo)
		m = hiveNewsFolders(ctx, s, paths, m, &reads)
		out.Items = append(out.Items, hivenews.Item{Repo: m.Repo, Number: m.Number, Title: m.Title, URL: m.URL, State: hivenews.StateMerged, At: m.MergedAt,
			Labels: m.Labels, Issues: mergedEntryIssues(m), Folders: m.Folders})
	}
	if !withOpen {
		return out, true
	}
	// The collect is not latency-bound and an edition can never be corrected,
	// so it waits for a fresh tracker body instead of taking a stale one: an
	// item recorded after the last completed build would otherwise be left
	// out of every edition, this day's included.
	body, _, _, _ := s.stageTrackerPayloadFrom(ctx, status, time.Now().UTC(), false, false)
	var tracker struct {
		Items []StageTrackerItem `json:"items"`
	}
	if body == nil || json.Unmarshal(body, &tracker) != nil {
		return hivenews.Collected{}, false
	}
	for _, it := range tracker.Items {
		item := hivenews.Item{Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL, Labels: it.Labels, Issues: trackerLinkedIssues(it)}
		switch {
		case it.Kind == "pr" && it.UpdatedAt != nil && !it.UpdatedAt.Before(start) && !s.isTrainPullRequest(it.Repo, it.Number):
			// An open pull request says what is open now, so its update
			// time may pass end (publisher.go's lateAfter).
			item.State, item.At = hivenews.StateOpen, *it.UpdatedAt
		case it.Kind == "issue" && it.CreatedAt != nil && !it.CreatedAt.Before(start) && it.CreatedAt.Before(end):
			// A reported issue is an event of the window, like a merge:
			// one created after end belongs to the next edition.
			item.State, item.At = hivenews.StateReported, *it.CreatedAt
		default:
			continue
		}
		addRepo(it.Repo)
		out.Items = append(out.Items, item)
	}
	return out, true
}

// hiveNewsFolders fills in the top folders a merged pull request changed when
// its ledger entry does not have them yet, and keeps them in the ledger so
// the next edition does not read them again. It runs only while an edition
// is collected: collectHiveNews hands it a reader only on the publisher's
// path, so a reader's page never waits for (or triggers) a code host. A read
// that fails, or a forge without the seam, leaves the entry as it was. It is
// a plain function handed the Server, like collectHiveNews above it, so the
// file keeps the shape its admission entry describes: no Server method.
func hiveNewsFolders(ctx context.Context, s *Server, reader forge.ChangedPathsReader, m MergedLedgerEntry, reads *int) MergedLedgerEntry {
	if len(m.Folders) > 0 || reader == nil || *reads >= hiveNewsMaxPathReads || ctx.Err() != nil {
		return m
	}
	*reads++
	rctx, cancel := context.WithTimeout(ctx, hiveNewsPathReadTimeout)
	defer cancel()
	paths, err := reader.ChangedPaths(rctx, m.Repo, m.Number)
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("hive news: changed files not read", "repo", m.Repo, "number", m.Number, "error", err)
		}
		return m
	}
	if m.Folders = hivenews.TopFolders(paths); len(m.Folders) > 0 {
		s.mergedLedger().Record(m, time.Now())
	}
	return m
}

// mergedEntryIssues is every issue a merged entry is linked to.
func mergedEntryIssues(m MergedLedgerEntry) []int {
	return appendIssue(append([]int(nil), m.LinkedIssues...), m.Issue)
}

// trackerLinkedIssues is every issue a tracker row is linked to in its own
// repository: the one it is nested under and the ones it closes or refers to.
func trackerLinkedIssues(it StageTrackerItem) []int {
	out := appendIssue(nil, it.NestedUnder)
	for _, l := range it.LinkedIssues {
		out = appendIssue(out, l.Number)
	}
	return out
}

func appendIssue(out []int, n int) []int {
	if n <= 0 || slices.Contains(out, n) {
		return out
	}
	return append(out, n)
}
