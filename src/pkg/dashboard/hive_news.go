package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/hivenews"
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
	// Sections are the parts of the page the owner chose to show.
	Sections config.NewsSections `json:"sections"`
}

// hiveNewsOnDemandResponse is GET /api/news/on-demand.
type hiveNewsOnDemandResponse struct {
	Edition hivenews.Edition `json:"edition"`
	// RecordShort is true when the window starts before the oldest merge on
	// record, so merges from the start of it may be missing. RecordSince is
	// that oldest merge; nil when there is none.
	RecordShort bool       `json:"record_short"`
	RecordSince *time.Time `json:"record_since,omitempty"`
}

// hiveNewsConfigPath is the Hive News settings (hivecommons/hive#28896).
const hiveNewsConfigPath = "/api/config/news"

// hiveNewsSettingsBody is the body of hiveNewsConfigPath. Every field is a
// pointer: a PUT changes only what it sends.
type hiveNewsSettingsBody struct {
	Enabled                 *bool    `json:"enabled"`
	PublishAt               *string  `json:"publishAt"`
	WindowH                 *int     `json:"windowH"`
	ShowHighlights          *bool    `json:"showHighlights"`
	ShowThemes              *bool    `json:"showThemes"`
	ShowProjects            *bool    `json:"showProjects"`
	ImageModelEnabled       *bool    `json:"imageModelEnabled"`
	ImageModel              *string  `json:"imageModel"`
	ImageModelSpendLimitUSD *float64 `json:"imageModelSpendLimitUsd"`
	ImageModelGateway       string   `json:"imageModelGateway,omitempty"`
	ImageModelCostEach      float64  `json:"imageModelCostEach,omitempty"`
	ImageModelEndpointReady bool     `json:"imageModelEndpointReady"`
}

// hiveNewsSettingsMu guards cfg.Dashboard.News: a save writes it while the
// page and the publisher read it (hivecommons/hive#29100).
var hiveNewsSettingsMu sync.RWMutex

func hiveNewsSettingsView(cfg *config.Config) hiveNewsSettingsBody {
	hiveNewsSettingsMu.RLock()
	defer hiveNewsSettingsMu.RUnlock()
	enabled, at, window, show := cfg.NewsEnabled(), cfg.NewsPublishAt(), int(cfg.NewsWindow()/time.Hour), cfg.NewsShownSections()
	clock := fmt.Sprintf("%02d:%02d", int(at.Hours()), int(at.Minutes())%60)
	imEnabled := cfg.NewsImageModelEnabled()
	imModel := cfg.NewsImageModel()
	imLimit := cfg.NewsImageModelSpendLimitUSD()
	endpoint, _, gwName := cfg.NewsImageModelEndpoint()
	return hiveNewsSettingsBody{
		Enabled: &enabled, PublishAt: &clock, WindowH: &window,
		ShowHighlights: &show.Highlights, ShowThemes: &show.Themes, ShowProjects: &show.Projects,
		ImageModelEnabled: &imEnabled, ImageModel: &imModel, ImageModelSpendLimitUSD: &imLimit,
		ImageModelGateway: gwName, ImageModelCostEach: cfg.NewsImageModelCostPerImageUSD(),
		ImageModelEndpointReady: endpoint != "",
	}
}

// applyHiveNewsSettings checks the whole body before it changes anything.
func applyHiveNewsSettings(news *config.DashboardNewsConfig, body hiveNewsSettingsBody) error {
	if body.PublishAt != nil {
		if _, err := config.ParseNewsPublishAt(*body.PublishAt); err != nil {
			return err
		}
	}
	if body.WindowH != nil && (*body.WindowH < 1 || *body.WindowH > config.MaxNewsWindowH) {
		return fmt.Errorf("an edition covers 1 to %d hours", config.MaxNewsWindowH)
	}
	if body.ImageModelSpendLimitUSD != nil {
		v := *body.ImageModelSpendLimitUSD
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0.01 || v > 100 {
			return errors.New("the image spending limit must be between $0.01 and $100")
		}
	}
	if body.PublishAt != nil {
		news.PublishAt = strings.TrimSpace(*body.PublishAt)
	}
	if body.WindowH != nil {
		news.WindowH = *body.WindowH
	}
	if body.ImageModelEnabled != nil {
		news.ImageModelEnabled = *body.ImageModelEnabled
	}
	if body.ImageModel != nil {
		news.ImageModel = strings.TrimSpace(*body.ImageModel)
	}
	if body.ImageModelSpendLimitUSD != nil {
		news.ImageModelSpendLimitUSD = *body.ImageModelSpendLimitUSD
	}
	for _, f := range []struct{ to, from **bool }{
		{&news.Enabled, &body.Enabled}, {&news.ShowHighlights, &body.ShowHighlights},
		{&news.ShowThemes, &body.ShowThemes}, {&news.ShowProjects, &body.ShowProjects},
	} {
		if *f.from != nil {
			*f.to = *f.from
		}
	}
	return nil
}

func hiveNewsShownSections(cfg *config.Config) config.NewsSections {
	hiveNewsSettingsMu.RLock()
	defer hiveNewsSettingsMu.RUnlock()
	return cfg.NewsShownSections()
}

// hiveNewsSaveMu keeps two saves from interleaving their read-modify-write.
var hiveNewsSaveMu sync.Mutex

// hiveNewsSettingsHandler reads and saves dashboard.news. Owner only. The
// publisher and the page read the settings every time, so a save needs no
// restart.
func hiveNewsSettingsHandler(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireOwnerRole(w, r) {
			return
		}
		if s.deps == nil || s.deps.Config == nil {
			jsonError(w, "config unavailable", http.StatusServiceUnavailable)
			return
		}
		cfg := s.deps.Config
		if r.Method == http.MethodPut {
			var body hiveNewsSettingsBody
			if err := decodeBody(r, &body); err != nil {
				jsonError(w, "invalid body", http.StatusBadRequest)
				return
			}
			hiveNewsSaveMu.Lock()
			defer hiveNewsSaveMu.Unlock()
			hiveNewsSettingsMu.RLock()
			previous := cfg.Dashboard.News
			hiveNewsSettingsMu.RUnlock()
			next := previous
			if err := applyHiveNewsSettings(&next, body); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			config.MarkDashboardSave()
			hiveNewsSettingsMu.Lock()
			cfg.Dashboard.News = next
			hiveNewsSettingsMu.Unlock()
			if status, err := s.saveConfigStrict(); err != nil {
				hiveNewsSettingsMu.Lock()
				cfg.Dashboard.News = previous
				hiveNewsSettingsMu.Unlock()
				s.logger.Error("hive news: settings not saved", "error", err)
				jsonError(w, "the settings could not be saved: "+err.Error(), status)
				return
			}
			view := hiveNewsSettingsView(cfg)
			s.auditFromRequest(r, "config_news", auditDetail("section", "news",
				"enabled", strconv.FormatBool(*view.Enabled), "publish_at", *view.PublishAt, "window_h", strconv.Itoa(*view.WindowH),
				"show_highlights", strconv.FormatBool(*view.ShowHighlights),
				"show_themes", strconv.FormatBool(*view.ShowThemes),
				"show_projects", strconv.FormatBool(*view.ShowProjects),
				"image_model_enabled", strconv.FormatBool(*view.ImageModelEnabled),
				"image_model", *view.ImageModel,
				"image_model_spend_limit_usd", strconv.FormatFloat(*view.ImageModelSpendLimitUSD, 'f', 2, 64)), "")
		}
		jsonResponse(w, hiveNewsSettingsView(cfg))
	}
}

// hiveNewsPickedWindow reads the window of an on-demand edition: either the
// last ?hours=N, or the days ?from= to ?to= in the hive's time zone, both
// included. A window never ends after now.
func hiveNewsPickedWindow(q url.Values, now time.Time, loc *time.Location) (start, end time.Time, err error) {
	if raw := q.Get("hours"); raw != "" {
		h, err := strconv.Atoi(raw)
		if err != nil || h < 1 || h > config.MaxNewsWindowH {
			return start, end, fmt.Errorf("hours is a number from 1 to %d", config.MaxNewsWindowH)
		}
		return now.Add(-time.Duration(h) * time.Hour), now, nil
	}
	start, errFrom := time.ParseInLocation(hivenews.DateLayout, q.Get("from"), loc)
	last, errTo := time.ParseInLocation(hivenews.DateLayout, q.Get("to"), loc)
	switch {
	case errFrom != nil || errTo != nil:
		return start, end, errors.New("give hours, or from and to as YYYY-MM-DD")
	case last.Before(start):
		return start, end, errors.New("the from date is after the to date")
	case start.After(now):
		return start, end, errors.New("the from date is in the future")
	}
	end = last.AddDate(0, 0, 1)
	if end.After(now) {
		end = now
	}
	return start, end, nil
}

// hiveNewsOnDemandHandler builds an edition for a window the reader picked.
// Nothing is stored.
func hiveNewsOnDemandHandler(s *Server, store *hivenews.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		set := hiveNewsSettings(s)
		if !set.Enabled {
			jsonError(w, "Hive News is off", http.StatusNotFound)
			return
		}
		now := time.Now()
		start, end, err := hiveNewsPickedWindow(r.URL.Query(), now, set.Location)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		p := hiveNewsPublisher(s)
		// A reader is waiting, so a tracker body that is a little old will
		// do: unlike a published edition this one can be asked for again.
		// The folder read stays with the background publisher: this page
		// serves what the ledger already holds.
		p.Collect = func(ctx context.Context, start, end time.Time, withOpen bool) (hivenews.Collected, bool) {
			return collectHiveNews(ctx, s, start, end, withOpen, true, false)
		}
		p.Now = func() time.Time { return now }
		e, ok := p.OnDemand(r.Context(), start, end)
		if !ok {
			jsonError(w, "the hive is still reading your projects; try again in a few minutes", http.StatusServiceUnavailable)
			return
		}
		// The reader picks a window, but the page is the same one, so the
		// edition carries its pictures like a published one (#28912).
		if store != nil {
			store.Borrow(&e)
		}
		resp := hiveNewsOnDemandResponse{Edition: *e.Illustrated(), RecordShort: true}
		// Since lists newest first, so the last entry is the oldest merge.
		if record := s.mergedLedger().Since(time.Time{}, now); len(record) > 0 {
			since := record[len(record)-1].MergedAt
			resp.RecordShort, resp.RecordSince = since.After(start), &since
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, resp)
	}
}

// hiveNewsSearchResponse is GET /api/news/search (#28899).
type hiveNewsSearchResponse struct {
	// Query is the query as it was asked, trimmed.
	Query string `json:"query"`
	// Results are the matching stories, newest edition first; each carries
	// its edition date and story id so it opens the story in its edition.
	Results []hivenews.SearchResult `json:"results"`
	// Project and Theme echo the narrowing that was asked for (#28978).
	Project string `json:"project,omitempty"`
	Theme   string `json:"theme,omitempty"`
	// Choices are the projects and themes that occur in the archived
	// editions: the only values the reader is offered to narrow by.
	Choices hivenews.SearchChoices `json:"choices"`
}

func hiveNewsSettings(s *Server) hivenews.Settings {
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	hiveNewsSettingsMu.RLock()
	defer hiveNewsSettingsMu.RUnlock()
	return hivenews.Settings{Enabled: cfg.NewsEnabled(), PublishAt: cfg.NewsPublishAt(), Window: cfg.NewsWindow(), Location: time.Local}
}

// registerHiveNewsRoutes serves the stored editions to anyone who may read
// the dashboard: the titles in them are the ones the activity monitor shows
// the same reader.
func registerHiveNewsRoutes(s *Server) {
	store := hivenews.NewStore(hiveNewsDir)
	settings := hiveNewsSettingsHandler(s)
	s.mux.HandleFunc("GET "+hiveNewsConfigPath, settings)
	s.mux.HandleFunc("PUT "+hiveNewsConfigPath, settings)
	s.mux.HandleFunc("GET /api/news/on-demand", hiveNewsOnDemandHandler(s, store))
	s.mux.HandleFunc("GET /api/news", func(w http.ResponseWriter, _ *http.Request) {
		set := hiveNewsSettings(s)
		var cfg *config.Config
		if s.deps != nil {
			cfg = s.deps.Config
		}
		resp := hiveNewsResponse{Enabled: set.Enabled, Archive: []hivenews.Summary{}, Sections: hiveNewsShownSections(cfg)}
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
		filter := hivenews.SearchFilter{
			Project: strings.TrimSpace(r.URL.Query().Get("project")),
			Theme:   strings.TrimSpace(r.URL.Query().Get("theme")),
		}
		results := hivenews.SearchStore(store, query, filter)
		if results == nil {
			results = []hivenews.SearchResult{}
		}
		if len(results) > hiveNewsSearchLimit {
			results = results[:hiveNewsSearchLimit]
		}
		w.Header().Set("Cache-Control", "no-store")
		jsonResponse(w, hiveNewsSearchResponse{Query: query, Results: results, Project: filter.Project, Theme: filter.Theme, Choices: hivenews.StoreChoices(store)})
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
	// A copy is served only for an edition that lists it, to the same readers
	// as the edition. The original file is never linked.
	s.mux.HandleFunc("GET /api/news/{year}/{month}/{day}/image/{file}", func(w http.ResponseWriter, r *http.Request) {
		file := r.PathValue("file")
		if !hiveNewsSettings(s).Enabled || !hivenews.ImageFileName.MatchString(file) {
			jsonError(w, "there is no such picture", http.StatusNotFound)
			return
		}
		date := r.PathValue("year") + "-" + r.PathValue("month") + "-" + r.PathValue("day")
		e, err := store.Get(date)
		if err != nil || !slices.ContainsFunc(e.Stories, func(st hivenews.Story) bool { return st.Photo != nil && st.Photo.File == file }) {
			jsonError(w, "there is no such picture", http.StatusNotFound)
			return
		}
		data, err := store.Image(date, file)
		if err != nil {
			jsonError(w, "there is no such picture", http.StatusNotFound)
			return
		}
		h := w.Header()
		h.Set("Content-Type", hivenews.MIME(file))
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
		_, _ = w.Write(data)
	})
	registerHiveNewsRFCRoutes(s, store) // hive_news_rfc.go (#28900)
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
	out, ok := collectHiveNews(ctx, s, start, now.Add(time.Minute), false, true, false)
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
			return collectHiveNews(ctx, s, start, end, withOpen, false, true)
		},
		Writer: hiveNewsWriter(s),
		Now:    time.Now,
		Logger: s.logger,
		Images: hiveNewsImageSource(s),
		Limits: func() hivenews.ImageLimits {
			var cfg *config.Config
			if s != nil && s.deps != nil {
				cfg = s.deps.Config
			}
			hiveNewsSettingsMu.RLock()
			defer hiveNewsSettingsMu.RUnlock()
			per, one, total := cfg.NewsImageLimits()
			return hivenews.ImageLimits{PerEdition: per, MaxBytes: one, TotalBytes: total}
		},
		GenerateImage: hiveNewsImageGenerator(s),
		ImageModelSettings: func() hivenews.ImageModelSettings {
			var cfg *config.Config
			if s != nil && s.deps != nil {
				cfg = s.deps.Config
			}
			hiveNewsSettingsMu.RLock()
			defer hiveNewsSettingsMu.RUnlock()
			return hivenews.ImageModelSettings{
				Enabled:       cfg.NewsImageModelEnabled(),
				Model:         cfg.NewsImageModel(),
				SpendLimitUSD: cfg.NewsImageModelSpendLimitUSD(),
				CostPerImage:  cfg.NewsImageModelCostPerImageUSD(),
			}
		},
	}
}

func hiveNewsImageGenerator(s *Server) hivenews.ImageGenerator {
	return func(ctx context.Context, model, prompt string) ([]byte, float64, error) {
		if s == nil || s.deps == nil || s.deps.Config == nil {
			return nil, 0, errors.New("config unavailable")
		}
		hiveNewsSettingsMu.RLock()
		endpoint, apiKey, _ := s.deps.Config.NewsImageModelEndpoint()
		costEach := s.deps.Config.NewsImageModelCostPerImageUSD()
		hiveNewsSettingsMu.RUnlock()
		if endpoint == "" {
			return nil, 0, errors.New("no model gateway or LiteLLM endpoint is configured for image generation")
		}
		return hivenews.GenerateOpenAIImage(ctx, http.DefaultClient, endpoint, apiKey, model, prompt, costEach)
	}
}

// hiveNewsImageSource reads pictures through the forge layer and fetches only
// from the hosts the forge serves attachments from. A hive whose forge has no
// picture reader keeps the drawn pictures.
func hiveNewsImageSource(s *Server) hivenews.ImageSource {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return hivenews.ImageSource{}
	}
	reader := forge.NewGitHubItemImageReader(s.deps.GHClient)
	return hivenews.ImageSource{
		List: func(ctx context.Context, repo string, number int) ([]hivenews.ImageRef, error) {
			refs, err := reader.ItemImages(ctx, repo, number)
			out := make([]hivenews.ImageRef, 0, len(refs))
			for _, r := range refs {
				out = append(out, hivenews.ImageRef{URL: r.URL, Alt: r.Alt})
			}
			return out, err
		},
		Get: hivenews.HTTPGet(forge.GitHubImageFetchHost),
	}
}

// HiveNewsModel resolves, for one edition, the model that words the
// stories; nil means there is none and the plain stories stand. cmd/hive
// supplies it from the hive's meetings model (meetings.llm), so this
// package never makes the model call itself.
type HiveNewsModel func(cfg *config.Config) hivenews.Completer

// SetHiveNewsModel installs the model resolver Hive News words its stories
// with (nil removes it). It may be called after the publisher has started:
// the resolver is read at each edition.
func (s *Server) SetHiveNewsModel(fn HiveNewsModel) {
	if fn == nil {
		s.hiveNewsModel.Store(nil)
		return
	}
	s.hiveNewsModel.Store(&fn)
}

// hiveNewsWriter words the stories with the model SetHiveNewsModel
// installed, charged to a daily budget of its own
// (dashboard.news.model_daily_tokens). The model is resolved at each
// edition; with none the writer has no model and the plain stories stand.
// Stories of private repositories also keep their plain words unless the
// owner turned dashboard.news.model_writes_private on.
func hiveNewsWriter(s *Server) func() *hivenews.Writer {
	budget := &hivenews.Budget{}
	return func() *hivenews.Writer {
		if s == nil || s.deps == nil || s.deps.Config == nil {
			return nil
		}
		cfg := s.deps.Config
		// The settings save replaces cfg.Dashboard.News under
		// hiveNewsSettingsMu; read the pair under the same lock so an
		// edition never sees a torn budget and private opt-in.
		hiveNewsSettingsMu.RLock()
		daily, writesPrivate := cfg.NewsModelDailyTokens(), cfg.NewsModelWritesPrivate()
		hiveNewsSettingsMu.RUnlock()
		if daily <= 0 {
			return nil
		}
		// The allowance is set under the Budget's own lock, like every
		// other write to it, so the type keeps its promise of being safe
		// for concurrent use.
		budget.SetDaily(daily)
		resolve := s.hiveNewsModel.Load()
		if resolve == nil || *resolve == nil {
			return nil
		}
		model := (*resolve)(cfg)
		if model == nil {
			return nil
		}
		return &hivenews.Writer{Model: model, Budget: budget, WritesPrivate: writesPrivate}
	}
}

// collectHiveNews reads the window from the hive's own records: merges from
// the merged ledger, open work from the tracker. Every repository of the
// status snapshot is listed. A repository is private unless publicRepos
// says otherwise, the test the activity monitor's rows use. With folders it
// also fills in the top folders a merged pull request changed through the
// forge layer's ChangedPathsReader — the only read that reaches a code host,
// so it is asked for by the background publisher alone; a reader's page
// (recentHiveNews below) passes false and serves what the ledger holds.
func collectHiveNews(ctx context.Context, s *Server, start, end time.Time, withOpen, preferStale, folders bool) (hivenews.Collected, bool) {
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
	// For a published edition the collect is not latency-bound and can never
	// be corrected, so it waits for a fresh tracker body instead of taking a stale one: an
	// item recorded after the last completed build would otherwise be left
	// out of every edition, this day's included.
	body, _, _, _ := s.stageTrackerPayloadFrom(ctx, status, time.Now().UTC(), false, preferStale)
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
