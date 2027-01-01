package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Buzzsaw CI panel (hivecommons/hive#24523, Buzzsaw 0.3).
//
// GET /api/buzzsaw/panel is a read-only proxy over Buzzsaw's `serve` JSON API
// (hivecommons/buzzsaw GET /v1/panel). It is opt-in: with HIVE_BUZZSAW_URL
// unset it answers state "disabled" and makes no outbound call. The handler
// never blocks on Buzzsaw: it returns the cached document and, at most once
// per refresh interval, starts one background fetch. A failed fetch keeps the
// last good document (stale) and waits a full interval before the next
// attempt, so an unreachable Buzzsaw cannot cause a request storm.

const (
	envBuzzsawURL     = "HIVE_BUZZSAW_URL"
	envBuzzsawRepo    = "HIVE_BUZZSAW_REPO"
	envBuzzsawBranch  = "HIVE_BUZZSAW_BRANCH"
	envBuzzsawRefresh = "HIVE_BUZZSAW_REFRESH"

	buzzsawDefaultRepo    = "hivecommons/hive"
	buzzsawDefaultBranch  = "v6"
	buzzsawDefaultRefresh = 10 * time.Minute
	buzzsawMinRefresh     = time.Minute
	// buzzsawFetchTimeout covers a cold Buzzsaw run that pages GitHub.
	buzzsawFetchTimeout = 10 * time.Minute
	buzzsawMaxBodyBytes = 1 << 20

	buzzsawStateDisabled    = "disabled"
	buzzsawStateLoading     = "loading"
	buzzsawStateReady       = "ready"
	buzzsawStateUnreachable = "unreachable"
)

type buzzsawConfig struct {
	BaseURL string
	Repo    string
	Branch  string
	Refresh time.Duration
}

func (c buzzsawConfig) enabled() bool { return c.BaseURL != "" }

// loadBuzzsawConfig reads the environment on every request, so a changed
// value takes effect without a restart. An invalid URL disables the panel and
// returns the reason.
func loadBuzzsawConfig() (buzzsawConfig, string) {
	c := buzzsawConfig{
		Repo:    buzzsawDefaultRepo,
		Branch:  buzzsawDefaultBranch,
		Refresh: buzzsawDefaultRefresh,
	}
	if v := strings.TrimSpace(os.Getenv(envBuzzsawRepo)); v != "" {
		c.Repo = v
	}
	if v := strings.TrimSpace(os.Getenv(envBuzzsawBranch)); v != "" {
		c.Branch = v
	}
	if v := strings.TrimSpace(os.Getenv(envBuzzsawRefresh)); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= buzzsawMinRefresh {
			c.Refresh = d
		}
	}
	raw := strings.TrimSpace(os.Getenv(envBuzzsawURL))
	if raw == "" {
		return c, ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return c, envBuzzsawURL + " must be an http or https URL"
	}
	c.BaseURL = strings.TrimRight(u.String(), "/")
	return c, ""
}

// buzzsawPanelResponse is the /api/buzzsaw/panel payload. Panel is Buzzsaw's
// /v1/panel document passed through unchanged.
type buzzsawPanelResponse struct {
	Enabled        bool            `json:"enabled"`
	State          string          `json:"state"`
	Message        string          `json:"message"`
	Stale          bool            `json:"stale"`
	FetchedAt      string          `json:"fetched_at,omitempty"`
	RefreshSeconds int             `json:"refresh_seconds,omitempty"`
	Panel          json.RawMessage `json:"panel,omitempty"`
}

// buzzsawRuntime caches the last document for one configuration.
type buzzsawRuntime struct {
	mu          sync.Mutex
	key         buzzsawConfig
	panel       json.RawMessage
	fetchedAt   time.Time
	lastAttempt time.Time
	lastErr     string
	inflight    bool

	repoStats          json.RawMessage
	repoStatsFetchedAt time.Time
	repoStatsAttemptAt time.Time
	repoStatsLastErr   string
	repoStatsInflight  bool

	client *http.Client // nil uses a client with buzzsawFetchTimeout
	now    func() time.Time
	// inline runs the refresh on the calling goroutine; tests use it.
	inline bool
}

func (b *buzzsawRuntime) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// snapshot returns the current response and starts a refresh when one is due.
func (b *buzzsawRuntime) snapshot() buzzsawPanelResponse {
	cfg, cfgErr := loadBuzzsawConfig()
	if !cfg.enabled() {
		msg := "Buzzsaw is not configured. Set " + envBuzzsawURL + " to the base URL of a running `buzzsaw serve` to show CI merge rate, cost per merged PR and recommendations here."
		if cfgErr != "" {
			msg = cfgErr + ". The Buzzsaw panel stays off until it is fixed."
		}
		return buzzsawPanelResponse{State: buzzsawStateDisabled, Message: msg}
	}

	now := b.clock()
	b.mu.Lock()
	if b.key != cfg {
		b.resetLocked(cfg)
	}
	if !b.inflight && (b.lastAttempt.IsZero() || now.Sub(b.lastAttempt) >= cfg.Refresh) {
		b.inflight = true
		b.lastAttempt = now
		if b.inline {
			b.mu.Unlock()
			b.refresh(cfg)
			b.mu.Lock()
		} else {
			go b.refresh(cfg)
		}
	}
	resp := buzzsawPanelResponse{Enabled: true, RefreshSeconds: int(cfg.Refresh / time.Second)}
	switch {
	case b.panel != nil:
		resp.State, resp.Panel, resp.FetchedAt = buzzsawStateReady, b.panel, b.fetchedAt.UTC().Format(time.RFC3339)
		if b.lastErr != "" {
			resp.Stale = true
			resp.Message = "Showing the last good reading. Buzzsaw could not be refreshed: " + b.lastErr + "."
		}
	case b.lastErr != "":
		resp.State = buzzsawStateUnreachable
		resp.Message = "Buzzsaw is not reachable: " + b.lastErr + ". The panel will try again in " + cfg.Refresh.String() + "."
	default:
		resp.State = buzzsawStateLoading
		resp.Message = "Reading Buzzsaw. The first reading can take a few minutes."
	}
	b.mu.Unlock()
	return resp
}

// last returns the last document and when it was read, and starts nothing.
func (b *buzzsawRuntime) last() (json.RawMessage, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.panel, b.fetchedAt
}

// repoStatsSnapshot starts one refresh of Buzzsaw's learned per-repository
// durations when it is due. It is separate from the panel refresh so an older
// Buzzsaw without /v1/repo-stats keeps serving its panel unchanged.
func (b *buzzsawRuntime) repoStatsSnapshot() (json.RawMessage, time.Time) {
	cfg, _ := loadBuzzsawConfig()
	if !cfg.enabled() {
		return nil, time.Time{}
	}
	now := b.clock()
	b.mu.Lock()
	if b.key != cfg {
		b.resetLocked(cfg)
	}
	if !b.repoStatsInflight && (b.repoStatsAttemptAt.IsZero() || now.Sub(b.repoStatsAttemptAt) >= cfg.Refresh) {
		b.repoStatsInflight = true
		b.repoStatsAttemptAt = now
		if b.inline {
			b.mu.Unlock()
			b.refreshRepoStats(cfg)
			b.mu.Lock()
		} else {
			go b.refreshRepoStats(cfg)
		}
	}
	doc, at := b.repoStats, b.repoStatsFetchedAt
	b.mu.Unlock()
	return doc, at
}

func (b *buzzsawRuntime) resetLocked(cfg buzzsawConfig) {
	b.key = cfg
	b.panel, b.fetchedAt, b.lastAttempt, b.lastErr = nil, time.Time{}, time.Time{}, ""
	b.repoStats, b.repoStatsFetchedAt, b.repoStatsAttemptAt, b.repoStatsLastErr = nil, time.Time{}, time.Time{}, ""
	b.inflight, b.repoStatsInflight = false, false
}

// refresh fetches one document and records the outcome.
func (b *buzzsawRuntime) refresh(cfg buzzsawConfig) {
	panel, err := b.fetch(cfg)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inflight = false
	if b.key != cfg {
		return // configuration changed while fetching; drop the result
	}
	if err != nil {
		b.lastErr = err.Error()
		slog.Warn("buzzsaw panel: refresh failed", "error", err)
		return
	}
	b.panel, b.fetchedAt, b.lastErr = panel, b.clock(), ""
}

func (b *buzzsawRuntime) refreshRepoStats(cfg buzzsawConfig) {
	doc, err := b.fetchRepoStats(cfg)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.repoStatsInflight = false
	if b.key != cfg {
		return
	}
	if err != nil {
		b.repoStatsLastErr = err.Error()
		slog.Warn("buzzsaw repo stats: refresh failed", "error", err)
		return
	}
	b.repoStats, b.repoStatsFetchedAt, b.repoStatsLastErr = doc, b.clock(), ""
}

func (b *buzzsawRuntime) fetch(cfg buzzsawConfig) (json.RawMessage, error) {
	q := url.Values{"repo": {cfg.Repo}, "branch": {cfg.Branch}}
	ctx, cancel := context.WithTimeout(context.Background(), buzzsawFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.BaseURL+"/v1/panel?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("bad request")
	}
	req.Header.Set("Accept", "application/json")
	client := b.client
	if client == nil {
		client = &http.Client{Timeout: buzzsawFetchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("buzzsaw answered HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, buzzsawMaxBodyBytes))
	if err != nil {
		return nil, errors.New("read failed")
	}
	var probe struct {
		SchemaVersion string `json:"schema_version"`
	}
	if json.Unmarshal(body, &probe) != nil || probe.SchemaVersion == "" {
		return nil, errors.New("the reply was not a Buzzsaw panel document")
	}
	return json.RawMessage(body), nil
}

func (b *buzzsawRuntime) fetchRepoStats(cfg buzzsawConfig) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), buzzsawFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.BaseURL+"/v1/repo-stats", nil)
	if err != nil {
		return nil, errors.New("bad repo stats request")
	}
	req.Header.Set("Accept", "application/json")
	client := b.client
	if client == nil {
		client = &http.Client{Timeout: buzzsawFetchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("repo stats connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("repo stats answered HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, buzzsawMaxBodyBytes))
	if err != nil {
		return nil, errors.New("repo stats read failed")
	}
	var probe struct {
		SchemaVersion string `json:"schema_version"`
	}
	if json.Unmarshal(body, &probe) != nil || probe.SchemaVersion == "" {
		return nil, errors.New("the reply was not a Buzzsaw repo stats document")
	}
	return json.RawMessage(body), nil
}

func (s *Server) handleBuzzsawPanel(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, s.buzzsaw.snapshot())
}
