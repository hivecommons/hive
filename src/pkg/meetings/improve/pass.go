package improve

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Item states reported by a Filer.
const (
	StateOpen    = "open"
	StateClosed  = "closed"
	StateUnknown = "unknown"
)

// Pass defaults.
const (
	DefaultWindow      = 14 * 24 * time.Hour
	DefaultBackoff     = 14 * 24 * time.Hour
	DefaultMaxPerPass  = 2
	DefaultMaxPerDay   = 3
	DefaultMinEvidence = 2
	DefaultSlowMS      = 7000
	DefaultTitlePrefix = "betty-improve: "
)

// FileRequest is one improvement item to file.
type FileRequest struct {
	Repo   string
	Theme  string
	Title  string
	Body   string
	Labels []string
}

// Filer files improvement items through the hive's existing issue path and
// reports their state. It never edits prompts, config or knowledge.
type Filer interface {
	// File creates one item and returns its ref. Filing the same title
	// twice must be idempotent (the GitHub path dedupes exact open titles).
	File(ctx context.Context, req FileRequest) (Ref, error)
	// State reports whether the item is still open or has closed.
	State(ctx context.Context, ref Ref) (string, error)
	// Annotate appends a note to the item (the before/after measurement).
	Annotate(ctx context.Context, ref Ref, note string) error
}

// Options configure a Pass.
type Options struct {
	Store *Store
	Filer Filer
	// Gaps optionally adds the sibling gap store's recent gaps.
	Gaps GapFeed
	// Repo is the repo improvement items are filed in.
	Repo string
	// Window bounds the signals a pass clusters.
	Window time.Duration
	// Backoff keeps a theme from being refiled for this long.
	Backoff     time.Duration
	MaxPerPass  int
	MaxPerDay   int
	MinEvidence int
	// SlowMS is the answer latency above which a turn is "slow".
	SlowMS      int64
	TitlePrefix string
	Labels      []string
	Now         func() time.Time
	Logger      *slog.Logger
}

// Result is one pass's outcome.
type Result struct {
	Candidates   []Candidate   `json:"candidates"`
	Filed        []Filed       `json:"filed"`
	Measurements []Measurement `json:"measurements"`
	Errors       []string      `json:"errors,omitempty"`
}

// Pass is the continual-improvement algorithm: cluster -> rank -> file ->
// measure.
type Pass struct {
	opts Options
}

// NewPass builds a pass, filling defaults.
func NewPass(opts Options) *Pass {
	if opts.Window <= 0 {
		opts.Window = DefaultWindow
	}
	if opts.Backoff <= 0 {
		opts.Backoff = DefaultBackoff
	}
	if opts.MaxPerPass <= 0 {
		opts.MaxPerPass = DefaultMaxPerPass
	}
	if opts.MaxPerDay <= 0 {
		opts.MaxPerDay = DefaultMaxPerDay
	}
	if opts.MinEvidence <= 0 {
		opts.MinEvidence = DefaultMinEvidence
	}
	if opts.SlowMS <= 0 {
		opts.SlowMS = DefaultSlowMS
	}
	if opts.TitlePrefix == "" {
		opts.TitlePrefix = DefaultTitlePrefix
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Pass{opts: opts}
}

// Run executes one pass. It measures closed items first, so a before/after
// result is recorded before new candidates are ranked.
func (p *Pass) Run(ctx context.Context) Result {
	now := p.opts.Now()
	var res Result
	p.measure(ctx, now, &res)

	cands := p.Candidates(now)
	res.Candidates = cands
	filed := p.opts.Store.Filed()

	// Caps: per pass and per UTC day.
	today := now.UTC().Truncate(24 * time.Hour)
	todayCount := 0
	for _, f := range filed {
		if !f.FiledAt.Before(today) {
			todayCount++
		}
	}
	budget := p.opts.MaxPerPass
	if left := p.opts.MaxPerDay - todayCount; left < budget {
		budget = left
	}
	if budget <= 0 {
		return res
	}

	seen := map[string]bool{}
	for _, c := range cands {
		if len(res.Filed) >= budget {
			break
		}
		if seen[c.Theme] || p.blocked(c.Theme, filed, now) {
			continue
		}
		seen[c.Theme] = true
		req := FileRequest{
			Repo: p.opts.Repo, Theme: c.Theme,
			Title:  p.opts.TitlePrefix + titleLabel(c),
			Body:   RenderEvidence(c, p.opts.Window),
			Labels: p.opts.Labels,
		}
		ref, err := p.opts.Filer.File(ctx, req)
		if err != nil {
			p.opts.Logger.Warn("[meetings] Betty improvement item not filed", "theme", c.Theme, "error", err)
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", c.Theme, err))
			continue
		}
		f := Filed{
			Ref: ref, Theme: c.Theme, Question: c.Question, Title: req.Title,
			Recommendation: c.Recommendation, FiledAt: now,
		}
		p.opts.Store.AddFiled(f)
		filed = append(filed, f)
		res.Filed = append(res.Filed, f)
	}
	return res
}

// Candidates ranks the current window's candidates without filing anything.
func (p *Pass) Candidates(now time.Time) []Candidate {
	signals := p.opts.Store.SignalsSince(now.Add(-p.opts.Window))
	if p.opts.Gaps != nil {
		for _, g := range p.opts.Gaps.RecentGaps(now.Add(-p.opts.Window)) {
			signals = append(signals, Signal{
				At: g.At, Intent: intentOr(g.Intent), Question: g.Question, Mode: g.Mode, Outcome: OutcomeGap,
			})
		}
	}
	return Cluster(signals, p.opts.MinEvidence, p.opts.SlowMS)
}

// blocked reports whether a theme already has an open item or was filed
// within the backoff window.
func (p *Pass) blocked(theme string, filed []Filed, now time.Time) bool {
	for _, f := range filed {
		if f.Theme != theme {
			continue
		}
		if f.ClosedAt == nil {
			return true
		}
		if now.Sub(f.FiledAt) < p.opts.Backoff {
			return true
		}
	}
	return false
}

// measure checks every filed item without a measurement; a closed item gets
// its before/after snapshot and an annotation.
func (p *Pass) measure(ctx context.Context, now time.Time, res *Result) {
	for _, f := range p.opts.Store.Filed() {
		if f.Measurement != nil {
			continue
		}
		state, err := p.opts.Filer.State(ctx, f.Ref)
		if err != nil {
			p.opts.Logger.Info("[meetings] Betty improvement item state unreadable", "title", f.Title, "error", err)
			continue
		}
		if state != StateClosed {
			continue
		}
		m := p.measurement(f, now)
		if err := p.opts.Filer.Annotate(ctx, f.Ref, m.Note); err != nil {
			p.opts.Logger.Warn("[meetings] Betty improvement measurement not annotated", "title", f.Title, "error", err)
			continue
		}
		closed := now
		f.ClosedAt = &closed
		f.Measurement = &m
		f.Annotated = true
		p.opts.Store.UpdateFiled(f)
		res.Measurements = append(res.Measurements, m)
	}
}

// measurement computes the before/after snapshot for f. Before is the
// window before filing; after is everything since.
func (p *Pass) measurement(f Filed, now time.Time) Measurement {
	before := p.opts.Store.SignalsSince(f.FiledAt.Add(-p.opts.Window))
	after := p.opts.Store.SignalsSince(f.FiledAt)
	m := Measurement{MeasuredAt: now}
	for _, sig := range before {
		if sig.At.After(f.FiledAt) || signalTheme(sig) != f.Theme {
			continue
		}
		m.BeforeAsks++
		if negative(sig) {
			m.BeforeNegatives++
		}
	}
	for _, sig := range after {
		if sig.At.After(now) || signalTheme(sig) != f.Theme {
			continue
		}
		m.AfterAsks++
		if negative(sig) {
			m.AfterNegatives++
		}
	}
	if m.BeforeAsks > 0 {
		m.RateBefore = float64(m.BeforeNegatives) / float64(m.BeforeAsks)
	}
	if m.AfterAsks > 0 {
		m.RateAfter = float64(m.AfterNegatives) / float64(m.AfterAsks)
	}
	m.DeltaPts = (m.RateAfter - m.RateBefore) * 100
	m.Note = measurementNote(m)
	return m
}

func measurementNote(m Measurement) string {
	if m.AfterAsks == 0 {
		return fmt.Sprintf("Betty improvement measurement: no new asks for this question cluster since the item was filed (before: %d asks, %d negative signals).",
			m.BeforeAsks, m.BeforeNegatives)
	}
	return fmt.Sprintf("Betty improvement measurement: repeat/gap rate on this question cluster before filing %.0f%% (%d asks, %d negative), after %.0f%% (%d asks, %d negative); change %+.0f points.",
		m.RateBefore*100, m.BeforeAsks, m.BeforeNegatives, m.RateAfter*100, m.AfterAsks, m.AfterNegatives, m.DeltaPts)
}

// negative reports a signal that counts against the cluster: a repeat, a
// correction, a gap or an unsourced answer.
func negative(sig Signal) bool {
	return sig.Repeated || sig.Corrected || sig.Outcome == OutcomeGap || sig.Outcome == OutcomeResearchTruncated ||
		sig.ResearchTruncated || (sig.Unsourced && sig.Outcome == OutcomeAnswered) || sig.Hedge ||
		sig.DirectAmbiguous || sig.ChannelMismatch
}

// titleLabel is a candidate's issue title label. The mode is included so a
// chat cluster and a voice cluster of the same question do not collide on
// the exact title (the GitHub path dedupes open titles).
func titleLabel(c Candidate) string {
	label := ThemeLabel(c.Question)
	if c.Mode != "" {
		label += " (" + c.Mode + ")"
	}
	return label
}

// RenderEvidence is the issue body: counts, normalized samples and the
// recommended fix. It carries no participant identity and no raw meeting
// speech beyond the normalized questions.
func RenderEvidence(c Candidate, window time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Betty's continual-improvement pass clustered %d low-quality turn(s) on one question cluster (window: %s, first seen %s, last seen %s).\n\n",
		c.Total, humanWindow(window), c.FirstSeen.UTC().Format(time.RFC3339), c.LastSeen.UTC().Format(time.RFC3339))
	b.WriteString("Failure mix:\n")
	for _, k := range []string{KindRepeated, KindCorrected, KindGap, KindUnsourced, KindSlow, KindResearchTruncated, KindHedge, KindDirectAmbiguous, KindChannelMismatch} {
		if n := c.Counts[k]; n > 0 {
			fmt.Fprintf(&b, "- %s: %d\n", k, n)
		}
	}
	b.WriteString("\nSample questions (normalized, no participant identities):\n")
	for _, s := range c.Samples {
		fmt.Fprintf(&b, "- %q\n", s)
	}
	fmt.Fprintf(&b, "\nRecommended fix: %s\n", FixText(c.Recommendation))
	b.WriteString("\nThis item was filed by Betty's improvement loop. The loop never edits her persona prompts, configuration or knowledge; a human or fix agent makes the change. When this item closes, a later pass measures the same signal on this cluster and annotates the change here.\n")
	return b.String()
}

func humanWindow(d time.Duration) string {
	days := int(d / (24 * time.Hour))
	if days > 0 {
		return fmt.Sprintf("%d days", days)
	}
	return d.String()
}

func intentOr(s string) string {
	switch s {
	case IntentQuestion, IntentAction, IntentChat:
		return s
	}
	return IntentQuestion
}
