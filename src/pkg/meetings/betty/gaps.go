package betty

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The unanswered-question feedback loop: when the persona cannot answer a
// meeting question from anything it knows, the miss is classified and
// recorded as a knowledge gap, then filed as work the hive's agents close by
// adding the missing knowledge from an authoritative source. A service
// outage (a 500 from a docs service, a timeout) is never recorded: only a
// source that had no knowledge counts.

// GapReason is why a turn became (or did not become) a knowledge gap.
type GapReason string

// Gap reasons.
const (
	// ReasonNoSource: no retriever or source produced a usable answer.
	ReasonNoSource GapReason = "no_source"
	// ReasonUnsourced: the model answered but no source supported it.
	ReasonUnsourced GapReason = "unsourced"
	// ReasonUnsure: the persona fell back to a generic "I'm not sure".
	ReasonUnsure GapReason = "unsure"
	// ReasonResearchTruncated: the research pipeline returned a truncated
	// or empty summary, so there was no usable answer. The defect is in the
	// pipeline, not in what the hive knows.
	ReasonResearchTruncated GapReason = "research_truncated"
	// ReasonProviderFailure: the meetings model call failed (a rate limit,
	// a timeout, a transport error). Not a knowledge gap: the model was
	// unavailable, not ignorant.
	ReasonProviderFailure GapReason = "provider_failure"
	// ReasonOutage: an applicable context source was unavailable (transport
	// or service failure). Not a knowledge gap.
	ReasonOutage GapReason = "outage"
	// ReasonDirectSourceDefect: a direct source answered the wrong thing
	// (for example a weather question resolved to the wrong place of the
	// same name). Recorded as evidence, not filed as a knowledge gap.
	ReasonDirectSourceDefect GapReason = "direct_source_defect"
	// ReasonHedgeMisuse: the answer was right and sourced but prefixed with
	// an unsure hedge. Recorded as evidence for the improvement loop, not
	// filed as a knowledge gap.
	ReasonHedgeMisuse GapReason = "hedge_misuse"
)

// Unanswered is the single classifier's verdict on one turn.
type Unanswered struct {
	Reason GapReason `json:"reason"`
	// File marks a true knowledge gap: one that should become filed work.
	// Borderline classes are recorded but not filed.
	File bool `json:"file"`
}

// IsGap reports whether the turn is a true knowledge gap that should be
// filed. A borderline class (a direct-source defect or a hedge misuse) is
// recorded but is not a gap.
func (u Unanswered) IsGap() bool { return u.File }

// Record reports whether the turn should be persisted at all. A context
// source outage says the services were down, not that the hive lacks the
// knowledge, so it is not recorded. A provider failure is recorded as a
// deduped reliability window, not as a knowledge gap.
func (u Unanswered) Record() bool {
	return u.Reason != "" && u.Reason != ReasonOutage
}

// Turn is the classifier's input: what the pipeline observed about one
// answer.
type Turn struct {
	// HasContext: usable snippets were offered to the model.
	HasContext bool
	// Outcomes: each retriever's result, so a miss and an outage differ.
	Outcomes []SourceOutcome
	// ModelErr is the model call's error, nil when a model answered.
	ModelErr error
	// Answered: a non-empty answer was produced.
	Answered bool
	// UsedSources are the context numbers the model cited.
	UsedSources []string
	// LocalAnswer: the answer came from the hive's own live state or the
	// product brief, which need no external source.
	LocalAnswer bool
	// FellBackUnsure: the persona replaced the answer with the generic
	// unsure line.
	FellBackUnsure bool
	// Hedged: the answer opens with an unsure phrase though it is sourced.
	Hedged bool
	// DirectSourceDefect: a direct source answered about the wrong entity
	// (for example the wrong place of the same name).
	DirectSourceDefect bool
	// ResearchTruncated: the research summary came back cut off or empty.
	ResearchTruncated bool
	// Clarify: the persona asked a question back instead of answering.
	Clarify bool
	// Researching: a deep dive was dispatched for this question.
	Researching bool
}

// ClassifyUnanswered is the single classifier for "Betty could not answer".
// A clarifying question or a dispatched deep dive is not a gap (she is
// handling it); a provider failure or an outage of an applicable source is
// not a knowledge gap; a wrong-entity direct answer or a hedged-but-sourced
// answer is recorded as borderline evidence but not filed.
func ClassifyUnanswered(t Turn) Unanswered {
	switch {
	case t.Clarify || t.Researching:
		return Unanswered{}
	case t.ResearchTruncated:
		// The pipeline cut the answer off: a real defect to file, but not a
		// gap to fill with knowledge.
		return Unanswered{Reason: ReasonResearchTruncated, File: true}
	case t.ModelErr != nil:
		return Unanswered{Reason: ReasonProviderFailure}
	case t.DirectSourceDefect:
		return Unanswered{Reason: ReasonDirectSourceDefect}
	case t.Hedged && len(t.UsedSources) > 0:
		return Unanswered{Reason: ReasonHedgeMisuse}
	case t.Answered && (len(t.UsedSources) > 0 || t.LocalAnswer):
		return Unanswered{}
	case anyUnavailable(t.Outcomes):
		return Unanswered{Reason: ReasonOutage}
	case !t.HasContext:
		if t.FellBackUnsure {
			return Unanswered{Reason: ReasonUnsure, File: true}
		}
		return Unanswered{Reason: ReasonNoSource, File: true}
	case t.FellBackUnsure:
		return Unanswered{Reason: ReasonUnsure, File: true}
	case !t.Answered:
		return Unanswered{Reason: ReasonNoSource, File: true}
	default:
		// Answered, with context available, but nothing supported it.
		return Unanswered{Reason: ReasonUnsourced, File: true}
	}
}

// anyUnavailable reports whether an applicable source was unavailable. If
// one was, the question was not fully checked against the sources that
// might have known it, so the turn is an outage, not a gap: a 500 from a
// docs service is not a gap in the hive's knowledge. Skipped sources do not
// apply and are ignored.
func anyUnavailable(outcomes []SourceOutcome) bool {
	for _, o := range outcomes {
		if o.Outcome == OutcomeUnavailable {
			return true
		}
	}
	return false
}

// Gap statuses.
const (
	// GapOpen is a true knowledge gap needing work.
	GapOpen = "open"
	// GapFiled is an open gap whose work item exists.
	GapFiled = "filed"
	// GapResolved is a gap whose work item was created.
	GapResolved = "resolved"
	// GapStale is an old unfiled gap.
	GapStale = "stale"
	// GapObserved is a borderline finding (a direct-source defect or a
	// hedge misuse) recorded as evidence but never auto-filed.
	GapObserved = "observed"
)

// Gap store defaults and bounds.
const (
	// GapFileName is the gap store in the meetings data directory.
	GapFileName = "gaps.json"
	// DefaultGapsMaxRows bounds the stored gaps.
	DefaultGapsMaxRows = 500
	// DefaultGapStaleAfter marks an open gap never filed this long after it
	// was last seen as stale.
	DefaultGapStaleAfter = 90 * 24 * time.Hour
	// maxGapQuestionRunes bounds a recorded question.
	maxGapQuestionRunes = 500
	// gapDedupeJaccard is the topic similarity at which two questions are
	// one gap, so a paraphrase bumps the count instead of adding a row.
	gapDedupeJaccard = 0.8
	gapFileVersion   = 1
	gapFileMode      = 0o600
	gapDirMode       = 0o700
)

// Gap is one recorded question the persona could not answer.
type Gap struct {
	ID         string          `json:"id"`
	Question   string          `json:"question"`
	Normalized string          `json:"normalized"`
	Topic      string          `json:"topic,omitempty"`
	Intent     string          `json:"intent,omitempty"`
	Reason     GapReason       `json:"reason"`
	Sources    []SourceOutcome `json:"sources,omitempty"`
	// MeetingID is where the question was asked: an id, never a person.
	// It stays in the per-hive store and never reaches a public issue.
	MeetingID string `json:"meeting_id,omitempty"`
	// Platform and Kind are the meeting platform name ("discord") and
	// whether the question was asked by voice or in chat. Neither is
	// sensitive, and both are safe to put on the public issue.
	Platform string `json:"platform,omitempty"`
	Kind     string `json:"kind,omitempty"`
	HiveID   string `json:"hive_id,omitempty"`
	Seen     int    `json:"seen"`
	Status   string `json:"status"`
	// ItemRef is the filed work item (an actions draft id) that closes the
	// gap, when one was filed.
	ItemRef   string    `json:"item_ref,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// GapRecord is what the engine submits for one unanswered turn.
type GapRecord struct {
	Question  string
	Reason    GapReason
	Sources   []SourceOutcome
	MeetingID string
	Platform  string
	Kind      string
	HiveID    string
	// File marks work to file (a true knowledge gap, a pipeline defect or a
	// provider reliability window); a borderline record is stored but not
	// filed.
	File bool
}

// GapSummary is the dashboard's view: counts and the most recent gaps.
type GapSummary struct {
	Open     int   `json:"open"`
	Filed    int   `json:"filed"`
	Resolved int   `json:"resolved"`
	Stale    int   `json:"stale"`
	Observed int   `json:"observed"`
	Total    int   `json:"total"`
	Gaps     []Gap `json:"gaps"`
}

// GapStore is the per-hive gap store. Safe for concurrent use.
type GapStore struct {
	path    string
	maxRows int
	now     func() time.Time
	log     *slog.Logger
	newID   func() string

	mu   sync.Mutex
	gaps map[string]*Gap
}

// GapStoreOptions configure a GapStore.
type GapStoreOptions struct {
	// Dir is the meetings data directory; empty keeps the store in memory.
	Dir     string
	MaxRows int
	Now     func() time.Time
	Logger  *slog.Logger
	NewID   func() string
}

type gapStoreFile struct {
	Version int   `json:"version"`
	Gaps    []Gap `json:"gaps"`
}

// NewGapStore opens <dir>/gaps.json. A missing file is an empty store; an
// unreadable one is an error so a damaged store is never replaced.
func NewGapStore(opts GapStoreOptions) (*GapStore, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxRows <= 0 {
		opts.MaxRows = DefaultGapsMaxRows
	}
	if opts.NewID == nil {
		opts.NewID = randomGapID
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &GapStore{maxRows: opts.MaxRows, now: opts.Now, log: log, newID: opts.NewID, gaps: map[string]*Gap{}}
	if opts.Dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(opts.Dir, gapDirMode); err != nil {
		return nil, fmt.Errorf("betty: creating gap store dir: %w", err)
	}
	s.path = filepath.Join(opts.Dir, GapFileName)
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("betty: reading %s: %w", GapFileName, err)
	}
	var f gapStoreFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("betty: decoding %s: %w", GapFileName, err)
	}
	for _, g := range f.Gaps {
		if g.ID == "" || g.Normalized == "" {
			continue
		}
		if g.Status == "" {
			g.Status = GapOpen
		}
		s.gaps[g.ID] = &g
	}
	return s, nil
}

func randomGapID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("gap_%d", time.Now().UnixNano())
	}
	return "gap_" + hex.EncodeToString(b)
}

// Record records one unanswered question. It normalizes the question and
// dedupes near-identical ones, bumping Seen and LastSeen instead of adding a
// row. It reports whether the gap still needs filing (new, or reopened by a
// repeat after it was resolved).
func (s *GapStore) Record(rec GapRecord) (Gap, bool, error) {
	question := strings.TrimSpace(rec.Question)
	norm := normalizeRequest(question)
	if norm == "" {
		return Gap{}, false, nil
	}
	now := s.now()
	question = clip(question, maxGapQuestionRunes)
	topic := TopicKey(question)

	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.findLocked(norm, topic); g != nil {
		g.Seen++
		g.LastSeen = now
		if rec.Reason != "" {
			g.Reason = rec.Reason
		}
		if len(rec.Sources) > 0 {
			g.Sources = rec.Sources
		}
		if rec.MeetingID != "" {
			g.MeetingID = rec.MeetingID
		}
		if rec.Platform != "" {
			g.Platform = rec.Platform
		}
		if rec.Kind != "" {
			g.Kind = rec.Kind
		}
		if rec.HiveID != "" {
			g.HiveID = rec.HiveID
		}
		reopened := g.Status == GapResolved || g.Status == GapStale
		if reopened {
			// The question came back: the fix did not stick. Reopen it and
			// file it once more (a borderline record stays observed).
			g.Status, g.ItemRef = GapOpen, ""
			if !rec.File {
				g.Status = GapObserved
			}
		}
		// File while the gap has no item yet: a first filing that failed is
		// retried on the next sighting, and the issue creator's exact-title
		// dedupe keeps that idempotent.
		needs := rec.File && g.Status == GapOpen && g.ItemRef == ""
		return *g, needs, s.saveLocked()
	}
	status := GapOpen
	if !rec.File {
		status = GapObserved
	}
	g := &Gap{
		ID: s.newID(), Question: question, Normalized: norm,
		Topic: strings.Join(topic, " "), Intent: gapIntent(question), Reason: rec.Reason,
		Sources: rec.Sources, MeetingID: rec.MeetingID, Platform: rec.Platform, Kind: rec.Kind,
		HiveID: rec.HiveID, Seen: 1, Status: status,
		FirstSeen: now, LastSeen: now,
	}
	s.gaps[g.ID] = g
	return *g, rec.File, s.saveLocked()
}

// findLocked returns an existing gap for the same question, by normalized
// text or near-identical topic; s.mu is held.
func (s *GapStore) findLocked(norm string, topic []string) *Gap {
	for _, g := range s.gaps {
		if g.Normalized == norm {
			return g
		}
	}
	if len(topic) == 0 {
		return nil
	}
	for _, g := range s.gaps {
		if Jaccard(TopicKey(g.Question), topic) >= gapDedupeJaccard {
			return g
		}
	}
	return nil
}

// MarkFiled records the work item that fills a gap.
func (s *GapStore) MarkFiled(id, itemRef string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.gaps[id]
	if !ok {
		return nil
	}
	g.Status, g.ItemRef = GapFiled, strings.TrimSpace(itemRef)
	g.LastSeen = s.now()
	return s.saveLocked()
}

// ResolveByItem marks the gap filed as itemRef resolved. It is the hook the
// actions pipeline calls when its draft is created.
func (s *GapStore) ResolveByItem(itemRef string) error {
	itemRef = strings.TrimSpace(itemRef)
	if itemRef == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, g := range s.gaps {
		if g.ItemRef == itemRef && g.Status == GapFiled {
			g.Status = GapResolved
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveLocked()
}

// Snapshot is the dashboard view: counts and the most recent gaps.
func (s *GapStore) Snapshot(limit int) GapSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := GapSummary{}
	list := s.sortedLocked()
	for _, g := range list {
		switch g.Status {
		case GapOpen:
			out.Open++
		case GapFiled:
			out.Filed++
		case GapResolved:
			out.Resolved++
		case GapStale:
			out.Stale++
		case GapObserved:
			out.Observed++
		}
	}
	out.Total = len(list)
	if limit <= 0 || limit > len(list) {
		limit = len(list)
	}
	out.Gaps = list[:limit]
	return out
}

// List returns every gap, newest first.
func (s *GapStore) List() []Gap {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedLocked()
}

// Filed returns the gaps whose work item exists and may now be closed,
// newest first. It is what the resolution reconciler checks.
func (s *GapStore) Filed() []Gap {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Gap
	for _, g := range s.sortedLocked() {
		if g.Status == GapFiled && g.ItemRef != "" {
			out = append(out, g)
		}
	}
	return out
}

// Resolve marks one gap resolved by id (the resolution reconciler).
func (s *GapStore) Resolve(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.gaps[id]
	if !ok || g.Status != GapFiled {
		return nil
	}
	g.Status = GapResolved
	return s.saveLocked()
}

func (s *GapStore) sortedLocked() []Gap {
	out := make([]Gap, 0, len(s.gaps))
	for _, g := range s.gaps {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

func (s *GapStore) saveLocked() error {
	// Prune even for an in-memory store, so the bounds and the stale mark
	// behave the same with or without a data dir (tests, a hive with no
	// meetings dir).
	s.pruneLocked()
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(gapStoreFile{Version: gapFileVersion, Gaps: s.sortedLocked()}, "", "  ")
	if err != nil {
		return err
	}
	return writeGapFile(s.path, data)
}

// pruneLocked marks very old unfiled gaps stale, then caps the store by
// dropping the oldest resolved gaps first, then the oldest stale, then the
// oldest of any status; s.mu is held.
func (s *GapStore) pruneLocked() {
	now := s.now()
	for _, g := range s.gaps {
		if g.Status == GapOpen && now.Sub(g.LastSeen) > DefaultGapStaleAfter {
			g.Status = GapStale
		}
	}
	if len(s.gaps) <= s.maxRows {
		return
	}
	dropped := 0
	list := s.sortedLocked()
	// sortedLocked is newest first; walk it oldest first for dropping.
	for _, status := range []string{GapResolved, GapStale, ""} {
		for i := len(list) - 1; i >= 0 && len(s.gaps) > s.maxRows; i-- {
			if status != "" && list[i].Status != status {
				continue
			}
			delete(s.gaps, list[i].ID)
			list = append(list[:i], list[i+1:]...)
			dropped++
		}
	}
	if dropped > 0 {
		s.log.Debug("[meetings] pruned knowledge gaps", "dropped", dropped, "max_rows", s.maxRows)
	}
}

func writeGapFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".gaps-*")
	if err != nil {
		return fmt.Errorf("betty: temp file: %w", err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, gapFileMode)
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("betty: writing %s: %w", GapFileName, werr)
	}
	return nil
}
