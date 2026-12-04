package improve

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Service ties the signal store to the improvement pass: it records turns
// (implements TurnRecorder), runs the pass on a cadence, and serves the
// compact dashboard view.
type Service struct {
	store    *Store
	pass     *Pass
	interval time.Duration
	log      *slog.Logger

	mu      sync.Mutex
	lastAt  time.Time
	lastErr string
}

// NewService builds a service.
func NewService(store *Store, pass *Pass, interval time.Duration, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Service{store: store, pass: pass, interval: interval, log: logger}
}

// RecordTurn implements TurnRecorder.
func (s *Service) RecordTurn(sig Signal) { s.store.RecordTurn(sig) }

// Interval is the configured pass cadence.
func (s *Service) Interval() time.Duration { return s.interval }

// RunPass runs one improvement pass and remembers its result for the view.
func (s *Service) RunPass(ctx context.Context) {
	res := s.pass.Run(ctx)
	s.mu.Lock()
	s.lastAt = s.pass.opts.Now()
	if len(res.Errors) > 0 {
		s.lastErr = res.Errors[0]
	} else {
		s.lastErr = ""
	}
	s.mu.Unlock()
	if err := s.store.Flush(); err != nil {
		s.log.Warn("[meetings] saving Betty improvement signals", "error", err)
	}
	s.log.Info("[meetings] Betty improvement pass done",
		"candidates", len(res.Candidates), "filed", len(res.Filed), "measurements", len(res.Measurements))
}

// ViewConfig is the effective settings the loop runs with.
type ViewConfig struct {
	IntervalHours int    `json:"interval_hours"`
	WindowDays    int    `json:"window_days"`
	BackoffDays   int    `json:"backoff_days"`
	MaxPerPass    int    `json:"max_per_pass"`
	MaxPerDay     int    `json:"max_per_day"`
	MinEvidence   int    `json:"min_evidence"`
	SlowMS        int64  `json:"slow_ms"`
	Repo          string `json:"repo,omitempty"`
}

// FiledView is one filed item for the dashboard.
type FiledView struct {
	Ref            Ref          `json:"ref"`
	Theme          string       `json:"theme"`
	Question       string       `json:"question"`
	Title          string       `json:"title"`
	Recommendation string       `json:"recommendation,omitempty"`
	Status         string       `json:"status"`
	FiledAt        time.Time    `json:"filed_at"`
	ClosedAt       *time.Time   `json:"closed_at,omitempty"`
	Measurement    *Measurement `json:"measurement,omitempty"`
}

// View is the compact "Betty improvement" dashboard payload.
type View struct {
	Enabled        bool          `json:"enabled"`
	Config         ViewConfig    `json:"config"`
	OpenCandidates []Candidate   `json:"open_candidates"`
	Filed          []FiledView   `json:"filed"`
	Measurements   []Measurement `json:"measurements"`
	SignalCount    int           `json:"signal_count"`
	LastRun        time.Time     `json:"last_run,omitempty"`
	LastError      string        `json:"last_error,omitempty"`
	GeneratedAt    time.Time     `json:"generated_at"`
}

// View builds the dashboard payload without filing anything.
func (s *Service) View() View {
	now := s.pass.opts.Now()
	cands := s.pass.Candidates(now)
	filed := s.store.Filed()
	var open []Candidate
	for _, c := range cands {
		if !s.pass.blocked(c.Theme, filed, now) {
			open = append(open, c)
		}
	}
	v := View{
		Enabled: true, OpenCandidates: open, SignalCount: s.store.SignalCount(), GeneratedAt: now,
		Config: ViewConfig{
			IntervalHours: int(s.interval / time.Hour),
			WindowDays:    int(s.pass.opts.Window / (24 * time.Hour)),
			BackoffDays:   int(s.pass.opts.Backoff / (24 * time.Hour)),
			MaxPerPass:    s.pass.opts.MaxPerPass,
			MaxPerDay:     s.pass.opts.MaxPerDay,
			MinEvidence:   s.pass.opts.MinEvidence,
			SlowMS:        s.pass.opts.SlowMS,
			Repo:          s.pass.opts.Repo,
		},
	}
	for _, f := range filed {
		fv := FiledView{
			Ref: f.Ref, Theme: f.Theme, Question: f.Question, Title: f.Title,
			Recommendation: f.Recommendation, Status: f.Status(), FiledAt: f.FiledAt,
			ClosedAt: f.ClosedAt, Measurement: f.Measurement,
		}
		v.Filed = append(v.Filed, fv)
		if f.Measurement != nil {
			v.Measurements = append(v.Measurements, *f.Measurement)
		}
	}
	// Newest filed first.
	for i, j := 0, len(v.Filed)-1; i < j; i, j = i+1, j-1 {
		v.Filed[i], v.Filed[j] = v.Filed[j], v.Filed[i]
	}
	// Latest measurements first, bounded.
	if len(v.Measurements) > 10 {
		v.Measurements = v.Measurements[len(v.Measurements)-10:]
	}
	for i, j := 0, len(v.Measurements)-1; i < j; i, j = i+1, j-1 {
		v.Measurements[i], v.Measurements[j] = v.Measurements[j], v.Measurements[i]
	}
	s.mu.Lock()
	v.LastRun, v.LastError = s.lastAt, s.lastErr
	s.mu.Unlock()
	return v
}

// MeetingsImproveView implements the dashboard's source.
func (s *Service) MeetingsImproveView() (any, error) { return s.View(), nil }
