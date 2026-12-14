package consolediag

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

// Query is one parsed read. Contributor, Instance, Session and Task select
// records exactly (Contributor case-insensitively); empty selects all.
type Query struct {
	Contributor string
	Instance    string
	Session     string
	Task        string
	Lines       int
	Since       time.Time
	Until       time.Time
	MinLevel    string
	Include     string
	Exclude     []string
	Cursor      string
}

// Line is one returned record with its identity and correlation metadata.
type Line struct {
	ID          uint64 `json:"id"`
	Kind        string `json:"kind"`
	Time        string `json:"time"`
	ReceivedAt  string `json:"received_at"`
	EventTime   string `json:"event_time,omitempty"`
	Source      string `json:"source"`
	Contributor string `json:"contributor"`
	Instance    string `json:"instance,omitempty"`
	Session     string `json:"session,omitempty"`
	RelayStart  string `json:"relay_start,omitempty"`
	Task        string `json:"task,omitempty"`
	Generation  int    `json:"generation,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Stream      string `json:"stream,omitempty"`
	Seq         uint64 `json:"seq,omitempty"`
	Level       string `json:"level,omitempty"`
	Text        string `json:"text"`
	Cut         bool   `json:"cut,omitempty"`
	FullBytes   int    `json:"full_bytes,omitempty"`
	GapReason   string `json:"gap_reason,omitempty"`
	GapCount    int    `json:"gap_count,omitempty"`
}

// Selectors echoes the selectors a read applied.
type Selectors struct {
	Contributor string `json:"contributor,omitempty"`
	Instance    string `json:"instance,omitempty"`
	Session     string `json:"session,omitempty"`
	Task        string `json:"task,omitempty"`
}

// Window is the time window a read applied, in UTC.
type Window struct {
	Since string `json:"since,omitempty"`
	Until string `json:"until,omitempty"`
}

// Redaction counts the spans one kind of read-time scrubbing replaced.
type Redaction struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Coverage says how much of the store a read examined.
type Coverage struct {
	Complete       bool   `json:"complete"`
	StoppedReason  string `json:"stopped_reason,omitempty"`
	ScannedRecords int    `json:"scanned_records"`
	MaxScanRecords int    `json:"max_scan_records"`
	CoveredFrom    string `json:"covered_from,omitempty"`
	CoveredUntil   string `json:"covered_until,omitempty"`
}

// Retention states the store's documented bounds.
type Retention struct {
	MaxAgeHours int `json:"max_age_hours"`
	MaxBytes    int `json:"max_bytes"`
}

// Result is the GET /api/logs/read?source=contributor-console payload. Its
// common fields carry the same names as crux/logread.Result.
type Result struct {
	Type      string    `json:"type"`
	Untrusted string    `json:"untrusted_content"`
	Status    string    `json:"status"`
	Source    string    `json:"source"`
	Reason    string    `json:"reason,omitempty"`
	HiveNow   string    `json:"hive_now"`
	Window    Window    `json:"window"`
	Selectors Selectors `json:"selectors"`

	LinesRequested int    `json:"lines_requested"`
	LinesApplied   int    `json:"lines_applied"`
	LinesClamped   bool   `json:"lines_clamped,omitempty"`
	MinLevel       string `json:"min_level,omitempty"`

	Lines      []Line `json:"lines"`
	LineCount  int    `json:"line_count"`
	GapCount   int    `json:"gap_count"`
	ByteCapped bool   `json:"byte_capped,omitempty"`
	ByteCap    int    `json:"result_byte_cap"`
	CutLines   int    `json:"cut_lines,omitempty"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`

	UnlevelledDropped int `json:"unlevelled_dropped,omitempty"`

	Redactions []Redaction `json:"redactions"`

	Coverage                   Coverage  `json:"coverage"`
	RetentionGap               bool      `json:"retention_gap,omitempty"`
	WindowBeforeOldestRetained bool      `json:"window_before_oldest_retained,omitempty"`
	OldestRetained             string    `json:"oldest_retained,omitempty"`
	Retention                  Retention `json:"retention"`

	// ClientStates lists the sharing state of every selected contributor
	// client the hub has heard from, so "no lines" can be told apart from
	// "sharing off" and "client cannot send".
	ClientStates []ClientState `json:"client_states"`
	StorageError string        `json:"storage_error,omitempty"`
}

// Complete reports whether the result covers the whole request: no scan
// bound, no retention gap, no byte cap, no gap record and no expired cursor.
func (r *Result) Complete() bool {
	return r.Status == StatusOK && r.Coverage.Complete && !r.RetentionGap && !r.WindowBeforeOldestRetained && !r.ByteCapped && r.GapCount == 0
}

type cursor struct {
	V      int    `json:"v"`
	Before uint64 `json:"b"`
	// Evicted is the store's evictedThrough when the cursor was issued.
	Evicted uint64 `json:"e"`
}

const cursorVersion = 1

var errBadCursor = errors.New("malformed cursor")

func encodeCursor(c cursor) string {
	c.V = cursorVersion
	raw, _ := json.Marshal(c)
	return hex.EncodeToString(raw)
}

func decodeCursor(s string) (cursor, error) {
	raw, err := hex.DecodeString(s)
	if err != nil {
		return cursor{}, errBadCursor
	}
	var c cursor
	if err := json.Unmarshal(raw, &c); err != nil || c.V != cursorVersion || c.Before == 0 {
		return cursor{}, errBadCursor
	}
	return c, nil
}

// ValidateCursor refuses a cursor this package did not issue.
func ValidateCursor(s string) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	_, err := decodeCursor(strings.TrimSpace(s))
	return err
}

// ClampLines applies the default and maximum line counts.
func ClampLines(n int) (int, bool) {
	switch {
	case n <= 0:
		return DefaultLines, false
	case n > MaxLines:
		return MaxLines, true
	default:
		return n, false
	}
}

// NotAvailable is the result of a read on a hive that keeps no console
// diagnostics.
func NotAvailable(q Query, reason string, now time.Time) *Result {
	res := newResult(q, now, Options{}.withDefaults())
	res.Status = StatusNotAvailable
	res.Reason = reason
	return res
}

func newResult(q Query, now time.Time, opts Options) *Result {
	res := &Result{
		Type:           "log_read",
		Untrusted:      UntrustedMarker,
		Status:         StatusOK,
		Source:         Source,
		HiveNow:        now.UTC().Format(time.RFC3339Nano),
		Selectors:      Selectors{Contributor: normalizeLogin(q.Contributor), Instance: q.Instance, Session: q.Session, Task: q.Task},
		LinesRequested: q.Lines,
		MinLevel:       q.MinLevel,
		ByteCap:        MaxResultBytes,
		Lines:          []Line{},
		Redactions:     []Redaction{},
		ClientStates:   []ClientState{},
		Coverage:       Coverage{MaxScanRecords: opts.MaxScanRecords},
		Retention:      Retention{MaxAgeHours: int(opts.MaxAge / time.Hour), MaxBytes: opts.MaxBytes},
	}
	if !q.Since.IsZero() {
		res.Window.Since = q.Since.UTC().Format(time.RFC3339Nano)
	}
	if !q.Until.IsZero() {
		res.Window.Until = q.Until.UTC().Format(time.RFC3339Nano)
	}
	res.LinesApplied, res.LinesClamped = ClampLines(q.Lines)
	return res
}

var levelRanks = map[string]int{"debug": 1, "info": 2, "warn": 3, "error": 4}

// Read serves one page, newest matching records last, paging backwards
// through next_cursor. Text is scrubbed again on the way out.
func (s *Store) Read(q Query) *Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictLocked()
	now := s.now()
	res := newResult(q, now, s.opts)
	res.StorageError = s.persistErr
	res.ClientStates = s.clientStatesLocked(res.Selectors)
	before := s.nextID
	if strings.TrimSpace(q.Cursor) != "" {
		c, err := decodeCursor(strings.TrimSpace(q.Cursor))
		if err != nil {
			res.Status, res.Reason = StatusCursorExpired, "the cursor is malformed or from another source; start again without a cursor"
			return res
		}
		if s.evictedThrough > c.Evicted && c.Evicted+1 < c.Before {
			res.Status, res.Reason = StatusCursorExpired, "records the cursor pointed at have been dropped by retention since it was issued; start again without a cursor"
			return res
		}
		before = c.Before
	}
	if len(s.records) > 0 {
		res.OldestRetained = s.records[0].ReceivedAt.Format(time.RFC3339Nano)
	}

	secrets := s.secrets()
	include := strings.ToLower(strings.TrimSpace(q.Include))
	var excludes []string
	for _, ex := range q.Exclude {
		if ex = strings.ToLower(strings.TrimSpace(ex)); ex != "" {
			excludes = append(excludes, ex)
		}
	}
	minRank := levelRanks[q.MinLevel]
	redactions := map[string]int{}

	// Records are in id order; find the newest one below the cursor.
	end := sort.Search(len(s.records), func(i int) bool { return s.records[i].ID >= before })
	var picked []Line
	bytes := 0
	i := end - 1
	scanned := 0
	stopped := ""
	for ; i >= 0; i-- {
		if len(picked) >= res.LinesApplied {
			break
		}
		if scanned >= s.opts.MaxScanRecords {
			stopped = "scan_bound"
			break
		}
		r := s.records[i]
		scanned++
		if !q.Until.IsZero() && r.ReceivedAt.After(q.Until) {
			continue
		}
		if !q.Since.IsZero() && r.ReceivedAt.Before(q.Since) {
			// Records are in receipt order: everything older is outside too.
			i = -1
			break
		}
		if !selects(res.Selectors, r) {
			continue
		}
		if res.Coverage.CoveredUntil == "" {
			res.Coverage.CoveredUntil = r.ReceivedAt.Format(time.RFC3339Nano)
		}
		res.Coverage.CoveredFrom = r.ReceivedAt.Format(time.RFC3339Nano)
		line := lineOf(r)
		if r.Kind == KindLine {
			text, counts := scrub(r.Text, secrets)
			line.Text = text
			for k, v := range counts {
				redactions[k] += v
			}
			if minRank > 0 {
				if r.Level == "" {
					res.UnlevelledDropped++
					continue
				}
				if levelRanks[r.Level] < minRank {
					continue
				}
			}
			lower := strings.ToLower(line.Text)
			if include != "" && !strings.Contains(lower, include) {
				continue
			}
			if containsAny(lower, excludes) {
				continue
			}
		}
		size := len(line.Text) + 512
		if bytes+size > MaxResultBytes-8*1024 && len(picked) > 0 {
			res.ByteCapped = true
			break
		}
		bytes += size
		picked = append(picked, line)
	}
	res.Coverage.ScannedRecords = scanned
	// Every record above index i was examined, so the next page starts at i.
	if i >= 0 {
		res.HasMore = true
		res.NextCursor = encodeCursor(cursor{Before: s.records[i].ID + 1, Evicted: s.evictedThrough})
	}
	if stopped != "" {
		res.Status = StatusIncomplete
		res.Coverage.StoppedReason = stopped
	} else {
		res.Coverage.Complete = true
	}
	// Oldest first in the result.
	for l, r := 0, len(picked)-1; l < r; l, r = l+1, r-1 {
		picked[l], picked[r] = picked[r], picked[l]
	}
	res.Lines = picked
	for _, l := range picked {
		if l.Kind == KindGap {
			res.GapCount++
		} else {
			res.LineCount++
		}
		if l.Cut {
			res.CutLines++
		}
	}
	for k, v := range redactions {
		res.Redactions = append(res.Redactions, Redaction{Kind: k, Count: v})
	}
	sort.Slice(res.Redactions, func(a, b int) bool { return res.Redactions[a].Kind < res.Redactions[b].Kind })

	// A read that reached the oldest retained record while earlier records
	// were dropped cannot say nothing older existed.
	if !res.HasMore && s.evictedThrough > 0 && (q.Since.IsZero() || len(s.records) == 0 || q.Since.Before(s.records[0].ReceivedAt)) {
		res.RetentionGap = true
		if !q.Since.IsZero() {
			res.WindowBeforeOldestRetained = true
		}
	}
	if res.Status == StatusOK && len(picked) == 0 && len(res.ClientStates) > 0 {
		res.Status, res.Reason = emptyStatus(res.ClientStates)
	}
	return res
}

func emptyStatus(states []ClientState) (string, string) {
	disabled, unsupported := 0, 0
	for _, c := range states {
		switch c.Sharing {
		case SharingEnabled:
			return StatusOK, ""
		case SharingDisabled:
			disabled++
		case SharingUnsupported:
			unsupported++
		}
	}
	if unsupported > 0 && disabled == 0 {
		return StatusUnsupportedClient, "the selected contributor's client cannot send console diagnostics (an older relay); no lines is not a healthy empty stream"
	}
	return StatusSharingDisabled, "the selected contributor has console diagnostic sharing turned off with this hive; no lines is not a healthy empty stream"
}

func (s *Store) clientStatesLocked(sel Selectors) []ClientState {
	out := []ClientState{}
	if sel.Contributor == "" && sel.Instance == "" {
		return out
	}
	for _, c := range s.clients {
		if sel.Contributor != "" && c.Contributor != sel.Contributor {
			continue
		}
		if sel.Instance != "" && c.Instance != sel.Instance {
			continue
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		return clientKey(out[i].Contributor, out[i].Instance) < clientKey(out[j].Contributor, out[j].Instance)
	})
	return out
}

func selects(sel Selectors, r Record) bool {
	return (sel.Contributor == "" || r.Contributor == sel.Contributor) &&
		(sel.Instance == "" || r.Instance == sel.Instance) &&
		(sel.Session == "" || r.Session == sel.Session) &&
		(sel.Task == "" || r.Task == sel.Task)
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func lineOf(r Record) Line {
	l := Line{
		ID: r.ID, Kind: r.Kind, Source: Source,
		Time:        r.ReceivedAt.Format(time.RFC3339Nano),
		ReceivedAt:  r.ReceivedAt.Format(time.RFC3339Nano),
		Contributor: r.Contributor, Instance: r.Instance, Session: r.Session,
		RelayStart: r.RelayStart, Task: r.Task, Generation: r.Generation,
		Origin: r.Origin, Stream: r.Stream, Seq: r.Seq, Level: r.Level,
		Text: r.Text, Cut: r.Cut, FullBytes: r.FullBytes,
		GapReason: r.GapReason, GapCount: r.GapCount,
	}
	if !r.EventTime.IsZero() {
		l.EventTime = r.EventTime.Format(time.RFC3339Nano)
	}
	return l
}
