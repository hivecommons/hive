package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// bettyGapFeed adapts the sibling unanswered-question gap store to the
// improvement pass. It reads the store's records; it never reimplements gap
// detection or filing.
type bettyGapFeed struct{ store *betty.GapStore }

// RecentGaps implements improve.GapFeed.
func (f bettyGapFeed) RecentGaps(since time.Time) []improve.Gap {
	if f.store == nil {
		return nil
	}
	var out []improve.Gap
	for _, g := range f.store.List() {
		if g.LastSeen.Before(since) {
			continue
		}
		out = append(out, improve.Gap{Question: g.Question, Intent: g.Intent, Mode: g.Kind, Reason: string(g.Reason), At: g.LastSeen})
	}
	return out
}

// Betty's continual-improvement loop (meetings.persona.improve). The loop
// records one structured signal per meeting turn (betty/signal.go), clusters
// the bad ones, and files one deduplicated, evidence-bearing issue per
// candidate through the same GitHub issue path the meeting drafts use. It
// never edits Betty's prompts, config or knowledge.

// improveIssueClient is the GitHub slice the improvement loop files through.
// *github.Client implements all three methods.
type improveIssueClient interface {
	CreateIssue(ctx context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error)
	IssueTitleState(ctx context.Context, owner, repo string, number int) (title, state string, isPR bool, err error)
	CreateIssueComment(ctx context.Context, repo string, number int, body string) error
}

// improveGitHubFiler files improvement items as the hive's App through the
// one issue path every hive filer uses (provenance, exact-title dedupe,
// secret scrubbing) and annotates closed items with their measurement.
type improveGitHubFiler struct {
	client func() improveIssueClient
	repo   string
}

// File implements improve.Filer.
func (f improveGitHubFiler) File(ctx context.Context, req improve.FileRequest) (improve.Ref, error) {
	c := f.client()
	if c == nil {
		return improve.Ref{}, errNoGitHub
	}
	repo := strings.Trim(strings.TrimSpace(req.Repo), "/")
	if repo == "" {
		repo = f.repo
	}
	if repo == "" {
		return improve.Ref{}, errors.New("no repo configured for Betty improvement items (meetings.persona.improve.repo)")
	}
	res, err := c.CreateIssue(ctx, github.CreateIssueRequest{ // writeback:gated — the hive's own improvement loop, not agent text
		Repo: repo, Title: req.Title, Body: req.Body, Labels: req.Labels, Origin: config.OriginSourceGovernor,
	})
	if err != nil {
		return improve.Ref{}, err
	}
	return improve.Ref{Repo: repo, Number: res.Number, URL: res.URL}, nil
}

// State implements improve.Filer.
func (f improveGitHubFiler) State(ctx context.Context, ref improve.Ref) (string, error) {
	if ref.Empty() {
		return improve.StateUnknown, nil
	}
	owner, name, ok := strings.Cut(ref.Repo, "/")
	if !ok || owner == "" || name == "" {
		return improve.StateUnknown, nil
	}
	c := f.client()
	if c == nil {
		return improve.StateUnknown, errNoGitHub
	}
	_, state, isPR, err := c.IssueTitleState(ctx, owner, name, ref.Number)
	if err != nil {
		return improve.StateUnknown, err
	}
	if isPR {
		return improve.StateUnknown, nil
	}
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "open":
		return improve.StateOpen, nil
	case "closed":
		return improve.StateClosed, nil
	}
	return improve.StateUnknown, nil
}

// Annotate implements improve.Filer.
func (f improveGitHubFiler) Annotate(ctx context.Context, ref improve.Ref, note string) error {
	if ref.Empty() || strings.TrimSpace(note) == "" {
		return nil
	}
	c := f.client()
	if c == nil {
		return errNoGitHub
	}
	return c.CreateIssueComment(ctx, ref.Repo, ref.Number, note) // writeback:gated — the hive's own improvement measurement, not agent text
}

// wireMeetingsImprove builds the improvement store, pass and service, or
// returns nil when the persona or the loop is off.
func wireMeetingsImprove(cfg *config.Config, store *meetings.Store, gh func() improveIssueClient, gaps improve.GapFeed, logger *slog.Logger) *improve.Service {
	if cfg == nil || store == nil {
		return nil
	}
	persona := cfg.Meetings.Persona.Resolve()
	if !persona.Enabled || !persona.Improve.Enabled {
		return nil
	}
	st, err := improve.NewStore(filepath.Join(store.Dir(), improve.FileName), improve.StoreOptions{Logger: logger})
	if err != nil {
		if logger != nil {
			logger.Error("[meetings] Betty improvement store unavailable; the loop is off", "error", err)
		}
		return nil
	}
	repo := persona.Improve.Repo
	if repo == "" {
		repo = cfg.MeetingsActionDefaultRepo()
	}
	pass := improve.NewPass(improve.Options{
		Store: st, Filer: improveGitHubFiler{client: gh, repo: repo}, Repo: repo, Gaps: gaps,
		Window: persona.Improve.Window, Backoff: persona.Improve.Backoff,
		MaxPerPass: persona.Improve.MaxPerPass, MaxPerDay: persona.Improve.MaxPerDay,
		MinEvidence: persona.Improve.MinEvidence, SlowMS: persona.Improve.SlowMS,
		Logger: logger,
	})
	return improve.NewService(st, pass, persona.Improve.Interval, logger)
}

// improveHeartbeatSummary converts the loop's summary into the hub
// heartbeat block the hub aggregates across the fleet.
func improveHeartbeatSummary(sum improve.Summary) *spoke.HeartbeatImprove {
	out := &spoke.HeartbeatImprove{Open: sum.Open, Filed: sum.Filed, Resolved: sum.Resolved, Themes: sum.Themes}
	for _, d := range sum.Deltas {
		hd := spoke.HeartbeatImproveDelta{Theme: d.Theme, RateBefore: d.RateBefore, RateAfter: d.RateAfter, DeltaPts: d.DeltaPts}
		if !d.MeasuredAt.IsZero() {
			hd.MeasuredAt = d.MeasuredAt.UTC().Format(time.RFC3339)
		}
		out.Deltas = append(out.Deltas, hd)
	}
	return out
}
