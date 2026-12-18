package main

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The unanswered-question feedback loop: a question Betty cannot answer is
// recorded as a gap (<meetings data dir>/gaps.json) and filed as a GitHub
// issue the hive's own agents close. The store is per hive, opened once and
// shared by every meeting's persona, the dashboard panel and the resolution
// reconciler.

// gapReconcileEvery is how often filed gap issues are checked for closure.
const gapReconcileEvery = 10 * time.Minute

// newMeetingsGapStore opens the gap store, or returns nil when the loop is
// off or the store cannot be read.
func newMeetingsGapStore(cfg *config.Config, store *meetings.Store, logger *slog.Logger) *betty.GapStore {
	if cfg == nil || store == nil {
		return nil
	}
	r := cfg.Meetings.Persona.Resolve()
	if !r.Enabled || !r.Gaps.Enabled {
		return nil
	}
	gs, err := betty.NewGapStore(betty.GapStoreOptions{Dir: store.Dir(), MaxRows: r.Gaps.MaxRows, Logger: logger})
	if err != nil {
		if logger != nil {
			logger.Error("[meetings] knowledge gap store unavailable; the unanswered-question loop is off", "error", err)
		}
		return nil
	}
	return gs
}

// gapIssueRepo is where gap issues are filed: meetings.persona.gaps.issue_repo,
// else the hive's primary/advisory repo.
func gapIssueRepo(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if repo := strings.Trim(cfg.Meetings.Persona.Resolve().Gaps.IssueRepo, "/"); repo != "" {
		return repo
	}
	return cfg.MeetingsActionDefaultRepo()
}

// gapIssueFiler files a gap as a GitHub issue through the hive's issue
// path (the hive's App, provenance-labelled, exact-title deduped, secret
// scrubbed by the client). The body is already sanitized by betty.
type gapIssueFiler struct {
	gh   func() gapIssueClient
	repo string
}

// gapIssueClient is the slice of *github.Client a gap filer uses.
type gapIssueClient interface {
	meetingIssueFiler
	CreateIssueComment(ctx context.Context, repo string, number int, body string) error
	WritebackAllowed(repo string, item writeback.Item, kind writeback.Kind, preview string) writeback.Decision
}

// FileGap implements betty.GapFiler.
func (f *gapIssueFiler) FileGap(ctx context.Context, g betty.Gap) (string, error) {
	c := f.gh()
	if c == nil {
		return "", errNoGitHub
	}
	if strings.TrimSpace(f.repo) == "" {
		return "", errors.New("no repo is configured for meeting gap issues")
	}
	// A gap is an issue the hive authors itself: own items are allowed
	// except where the operator has paused the repo.
	if !c.WritebackAllowed(f.repo, writeback.Item{HiveAuthored: true}, writeback.KindIssueFile, betty.GapIssueTitle(g)).Allowed {
		return "", errors.New("writeback gate refused the meeting gap issue")
	}
	res, err := c.CreateIssue(ctx, github.CreateIssueRequest{ // writeback:gated — WritebackAllowed consulted above
		Repo:   f.repo,
		Title:  betty.GapIssueTitle(g),
		Body:   betty.GapIssueBody(g),
		Labels: []string{betty.GapIssueLabel},
		// Provenance: a non-lane, hive-internal source. The exact open-title
		// dedupe is on, so a repeated question returns the existing issue.
		Origin: config.OriginSourceDashboard,
	})
	if err != nil {
		return "", err
	}
	return res.URL, nil
}

// CommentGap implements betty.GapCommenter: a repeat of a filed gap is
// noted on its issue instead of opening a duplicate.
func (f *gapIssueFiler) CommentGap(ctx context.Context, g betty.Gap) error {
	c := f.gh()
	if c == nil {
		return errNoGitHub
	}
	owner, repo, number, ok := parseIssueURL(g.ItemRef)
	if !ok {
		return nil
	}
	full := owner + "/" + repo
	if !c.WritebackAllowed(full, writeback.Item{Number: number, HiveAuthored: true}, writeback.KindIssueFile, betty.GapSeenNote(g)).Allowed {
		return nil
	}
	return c.CreateIssueComment(ctx, full, number, betty.GapSeenNote(g)) // writeback:gated — WritebackAllowed consulted above
}

// gapIssueState is the slice of *github.Client the resolution reconciler
// uses.
type gapIssueState interface {
	IssueTitleState(ctx context.Context, owner, repo string, number int) (title, state string, isPR bool, err error)
}

// reconcileGaps resolves a gap when its filed issue is closed. gh is read
// on every tick so it may be wired after this starts.
func reconcileGaps(ctx context.Context, gs *betty.GapStore, gh func() gapIssueState, logger *slog.Logger) {
	if gs == nil {
		return
	}
	t := time.NewTicker(gapReconcileEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c := gh()
			if c == nil {
				continue
			}
			for _, g := range gs.Filed() {
				owner, repo, number, ok := parseIssueURL(g.ItemRef)
				if !ok {
					continue
				}
				_, state, isPR, err := c.IssueTitleState(ctx, owner, repo, number)
				if err != nil || isPR {
					continue
				}
				if strings.EqualFold(state, "closed") {
					if err := gs.Resolve(g.ID); err != nil && logger != nil {
						logger.Warn("[meetings] knowledge gap not resolved", "gap", g.ID, "error", err)
					}
				}
			}
		}
	}
}

// parseIssueURL reads owner, repo and number from a GitHub issue URL.
func parseIssueURL(ref string) (owner, repo string, number int, ok bool) {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || u.Host == "" {
		return "", "", 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "issues" {
		return "", "", 0, false
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 {
		return "", "", 0, false
	}
	return parts[0], parts[1], n, true
}

// meetingsGaps adapts the gap store to the dashboard's
// MeetingsGapsService (GET /api/meetings/gaps).
type meetingsGaps struct{ store *betty.GapStore }

// Summary returns the counts by status and the most recent gaps, newest
// first.
func (m *meetingsGaps) Summary(limit int) (any, error) { return m.store.Snapshot(limit), nil }
