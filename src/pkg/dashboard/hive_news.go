package dashboard

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/hivenews"
)

// Hive News (hivecommons/hive#28901): a daily newspaper of what happened
// across the projects the hive looks after. The edition model, the
// immutable store, the plain builder and search live in pkg/hivenews; this
// file wires them into the dashboard: the archive and search API the Hive
// News section reads (#28899), today's on-demand front page, and the daily
// publisher that fills missed days from the merge record the hive already
// keeps.
//
// Everything here answers from what the hive already holds — the merged
// ledger for merged pull requests, config for the managed repositories,
// publicRepos() for the private/public test — so no code-host call and no
// hand-built github.com link is added (#28901 hard rule 1). Item URLs are
// whatever the ledger's webhook snapshots carried, and empty when unknown.
//
// The helpers below the handlers are plain functions taking *Server rather
// than Server methods, so the shape admission baseline grows only for the
// handler and lifecycle methods the route table needs
// (shape_admission_test.go).

// hiveNewsDir is where published editions persist, one JSON file per day;
// tests point it elsewhere. A hive without the volume keeps editions in
// memory for the process lifetime, like the merged ledger does.
var hiveNewsDir = "/data/hive-news"

// hiveNewsPublishInterval is how often the publisher looks for days whose
// edition is due. A day is only published once complete, so an hourly look
// means an edition lands within an hour of midnight UTC and never changes
// after that (#28901: published editions do not change). The publishing
// time becomes a setting in #28896.
const hiveNewsPublishInterval = time.Hour

// hiveNewsSearchLimit caps one search's results; enough to scan, small
// enough that one broad query cannot flood the page.
const hiveNewsSearchLimit = 50

// hiveNewsClock is the clock the publisher and today's page read; a var so
// tests pin the instant. Production reads time.Now.
var hiveNewsClock = time.Now

// hiveNewsState is the lazily-built edition store. One field on Server so
// the shape admission baseline grows by one, not two.
type hiveNewsState struct {
	once  sync.Once
	store *hivenews.Store
}

// hiveNews returns the server's edition store, building it on first use:
// files under the data volume when it exists (memory only otherwise),
// exactly how the merged ledger degrades without /data.
func (s *Server) hiveNews() *hivenews.Store {
	if s == nil {
		return nil
	}
	s.hiveNews.once.Do(func() {
		dir := hiveNewsDir
		if _, err := os.Stat(filepath.Dir(dir)); err != nil {
			dir = ""
		}
		s.hiveNews.store = hivenews.NewStore(dir)
	})
	return s.hiveNews.store
}

// hiveNewsManagedRepos lists every repository the hive manages, for the
// per-repository sections. A repository nothing happened in is still
// named (#28901 "Sections").
func hiveNewsManagedRepos(s *Server) []string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	return s.deps.Config.ManagedRepos()
}

// hiveNewsIsPublic is the same private/public test the "report this row"
// form uses (#28805): editions record which repos they drew on are private.
func hiveNewsIsPublic(s *Server, repo string) bool {
	return s.publicRepos().allows(repo)
}

// hiveNewsItems converts merged-ledger entries in [since, until) into
// builder items. The URL is the one the ledger's snapshot carried, never
// hand-built.
func hiveNewsItems(s *Server, since, until time.Time) []hivenews.Item {
	entries := s.mergedLedger().Since(since, until)
	items := make([]hivenews.Item, 0, len(entries))
	for _, e := range entries {
		items = append(items, hivenews.Item{
			Repo:       e.Repo,
			Number:     e.Number,
			Kind:       hivenews.KindMerged,
			Title:      e.Title,
			URL:        e.URL,
			At:         e.MergedAt,
			Author:     e.Author,
			AuthorKind: e.AuthorKind,
			Issue:      e.Issue,
		})
	}
	return items
}

// hiveNewsToday builds today's front page on demand from the merge record:
// the UTC day in progress, marked on demand and never archived (#28896
// turns reader-picked windows into the same shape).
func hiveNewsToday(s *Server, now time.Time) *hivenews.Edition {
	start := hivenews.UTCDayStart(now)
	e, err := hivenews.Build(hivenews.BuildOptions{
		Date:        start.Format("2006-01-02"),
		GeneratedAt: now,
		OnDemand:    true,
		Items:       hiveNewsItems(s, start, now),
		Repos:       hiveNewsManagedRepos(s),
		IsPublic:    func(repo string) bool { return hiveNewsIsPublic(s, repo) },
	})
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("hive news today build failed", "error", err)
		}
		return nil
	}
	return e
}

// registerHiveNewsRoutes wires the Hive News API. Routes register
// unconditionally; a hive without a data volume serves its in-memory
// archive, and a hive with no editions yet answers empty lists, not 404s.
func (s *Server) registerHiveNewsRoutes() {
	s.mux.HandleFunc("GET /api/hive-news/editions", s.handleHiveNewsEditions)
	s.mux.HandleFunc("GET /api/hive-news/editions/{date}", s.handleHiveNewsEdition)
	s.mux.HandleFunc("GET /api/hive-news/search", s.handleHiveNewsSearch)
}

// hiveNewsEditionSummary is one row of the archive list.
type hiveNewsEditionSummary struct {
	Date          string `json:"date"`
	GeneratedFrom int    `json:"generated_from"`
	StoryCount    int    `json:"story_count"`
	// Headline is the lead story's headline, the day's headline in the
	// archive list.
	Headline string `json:"headline,omitempty"`
}

// handleHiveNewsEditions serves GET /api/hive-news/editions: today's
// on-demand front page plus the archive list, newest first.
func (s *Server) handleHiveNewsEditions(w http.ResponseWriter, r *http.Request) {
	if !requireMergerOrOwnerRole(w, r) {
		return
	}
	store := s.hiveNews()
	editions := make([]hiveNewsEditionSummary, 0, 8)
	for _, date := range store.List() {
		e, err := store.Load(date)
		if err != nil {
			continue
		}
		row := hiveNewsEditionSummary{Date: e.Date, GeneratedFrom: e.GeneratedFrom, StoryCount: len(e.Stories)}
		if len(e.Stories) > 0 {
			row.Headline = e.Stories[0].Headline
		}
		editions = append(editions, row)
	}
	jsonResponse(w, map[string]any{
		"today":    hiveNewsToday(s, hiveNewsClock()),
		"editions": editions,
	})
}

// handleHiveNewsEdition serves GET /api/hive-news/editions/{date}: one
// published edition exactly as it was published.
func (s *Server) handleHiveNewsEdition(w http.ResponseWriter, r *http.Request) {
	if !requireMergerOrOwnerRole(w, r) {
		return
	}
	date := r.PathValue("date")
	e, err := s.hiveNews().Load(date)
	if err != nil {
		jsonError(w, "no hive news edition for "+date, http.StatusNotFound)
		return
	}
	jsonResponse(w, e)
}

// handleHiveNewsSearch serves GET /api/hive-news/search?q=: stories from
// every archived edition that match, newest edition first (#28899).
// Today's on-demand page is not searched: it is still changing, and the
// same input must always give the same results.
func (s *Server) handleHiveNewsSearch(w http.ResponseWriter, r *http.Request) {
	if !requireMergerOrOwnerRole(w, r) {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	results := hivenews.SearchStore(s.hiveNews(), query)
	if len(results) > hiveNewsSearchLimit {
		results = results[:hiveNewsSearchLimit]
	}
	jsonResponse(w, map[string]any{
		"query":   query,
		"results": results,
	})
}

// StartHiveNewsPublisher runs the daily edition publisher until ctx ends:
// every tick it publishes an edition for each completed UTC day that has
// merge record items and no edition yet, so a hive that was down or just
// installed fills its archive from the merge record it already keeps
// (#28901 "Editions"). The first pass runs at once, so the archive is
// current the moment the hive boots. It returns at once when there is
// nowhere to publish (no store) and never blocks the caller.
func (s *Server) StartHiveNewsPublisher(ctx context.Context) {
	store := s.hiveNews()
	if store == nil {
		return
	}
	source := func(day time.Time) []hivenews.Item {
		return hiveNewsItems(s, day, day.Add(24*time.Hour))
	}
	spawnBackgroundLoop(s.logger, "hive-news-publisher", func() {
		ticker := time.NewTicker(hiveNewsPublishInterval)
		defer ticker.Stop()
		for {
			hivenews.CatchUpWithLogging(ctx, orDefaultLogger(s.logger), store, source, hiveNewsClock(), hivenews.CatchUpOptions{
				Repos:    hiveNewsManagedRepos(s),
				IsPublic: func(repo string) bool { return hiveNewsIsPublic(s, repo) },
			})
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}
