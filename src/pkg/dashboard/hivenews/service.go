package hivenews

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Service serves Hive News and publishes the daily edition. It is wired
// into the dashboard through Sources (function fields over the hive's own
// records) and a Store on the data volume; it holds no other state beyond
// a short-lived cache of today's front page.
type Service struct {
	src   Sources
	store *Store
	now   func() time.Time
	log   *slog.Logger

	cacheMu   sync.Mutex
	cached    *Edition
	cachedGen time.Time

	// publishMu guards publishFloor: the newest UTC day a publisher pass
	// has already handled (published or deliberately skipped), so a pass
	// walks only the days that are new since the last one.
	publishMu    sync.Mutex
	publishFloor time.Time
}

const (
	// todayCacheTTL bounds how long today's live front page is reused
	// between builds. The page itself holds still (rule 8 of the issue):
	// a reader who wants the latest refreshes; a build per request would
	// only hammer the tracker payload for one reader's repeated loads.
	todayCacheTTL = time.Minute
	// publishInterval is how often the publisher looks for a day whose
	// edition is due. An edition is due once its UTC day has ended; the
	// first look after midnight publishes it.
	publishInterval = 10 * time.Minute
	// backfillDays bounds how far back a first pass publishes the days
	// the hive missed while it was down, from the merge record it
	// already keeps. 90 days matches the merge record's retention.
	backfillDays = 90
)

// New returns a service over src and store.
func New(src Sources, store *Store) *Service {
	now := src.Now
	if now == nil {
		now = time.Now
	}
	return &Service{src: src, store: store, now: now, log: slog.Default()}
}

// SetLogger points the service at the dashboard's logger.
func (s *Service) SetLogger(l *slog.Logger) {
	if l != nil {
		s.log = l
	}
}

// buildDay gathers the facts for one UTC day and builds its edition.
// live is today's front page; late marks an edition built after its day
// from the merge record alone, which leaves out "still being worked on"
// because nobody recorded that at the time.
func (s *Service) buildDay(day time.Time, live, late bool) Edition {
	windowStart := UTCDay(day)
	windowEnd := windowStart.Add(24 * time.Hour)
	now := s.now()

	// The merge record is the complete fact for a past day; for today it
	// is read up to now.
	until := windowEnd
	if live && now.Before(until) {
		until = now
	}
	var merged []MergedEntry
	if s.src.MergedSince != nil {
		merged = s.src.MergedSince(windowStart, until)
	}

	// What is still open comes from the activity monitor's current list.
	// It is today's fact, and it stands in for a day's end only while the
	// edition is built close to that end: an on-time publisher looks every
	// publishInterval, so a build later than one interval after the day
	// ended means the hive was down when the day turned and nobody
	// recorded what was open at the time (#28901: such an edition is built
	// from the merge record alone). A late day is always far past that
	// grace; today's live page is always inside it.
	var open []OpenItem
	if s.src.OpenItems != nil && now.Sub(windowEnd) <= publishInterval {
		if items, ok := s.src.OpenItems(); ok {
			open = items
		}
	}

	var repos []Repo
	if s.src.Repos != nil {
		repos = s.src.Repos()
	}

	return Build(Facts{
		Date:        DayNumber(windowStart),
		WindowStart: windowStart,
		WindowEnd:   windowEnd,
		GeneratedAt: now,
		Merged:      merged,
		Open:        open,
		Repos:       repos,
		IsPublic:    s.src.IsPublic,
		Live:        live,
		Late:        late,
	})
}

// Today returns today's live front page: the edition for the current UTC
// day, built on request and not part of the archive until its day ends.
// It is cached for todayCacheTTL so repeated loads share one build.
func (s *Service) Today() Edition {
	s.cacheMu.Lock()
	if s.cached != nil && s.now().Sub(s.cachedGen) < todayCacheTTL {
		ed := *s.cached
		s.cacheMu.Unlock()
		return ed
	}
	s.cacheMu.Unlock()

	ed := s.buildDay(s.now(), true, false)

	s.cacheMu.Lock()
	// Keep whichever build is newer; two concurrent loads may race.
	if s.cached == nil || !ed.GeneratedAt.Before(s.cached.GeneratedAt) {
		s.cached = &ed
		s.cachedGen = s.now()
	}
	out := *s.cached
	s.cacheMu.Unlock()
	return out
}

// Edition returns one day's edition: today's live front page for today,
// the published file for a past day. ok is false for a past day with no
// published edition or a day still in the future.
func (s *Service) Edition(day time.Time) (Edition, bool) {
	today := UTCDay(s.now())
	switch d := UTCDay(day); {
	case d.Equal(today):
		return s.Today(), true
	case d.After(today):
		return Edition{}, false
	default:
		return s.store.Load(d)
	}
}

// Archive lists the published editions, newest first.
func (s *Service) Archive() []ArchiveDay {
	return s.store.Archive()
}

// StartPublisher runs the daily edition schedule until ctx ends: after a
// UTC day ends, its edition is published once, from the grouped lists the
// plain builder makes (the model-written version is a later slice,
// #28898). Days the hive missed while it was down are published when it
// is back, from the merge record alone. A store with no directory (no
// data volume) publishes nothing.
func (s *Service) StartPublisher(ctx context.Context) {
	if s == nil || s.store == nil || s.store.dir == "" {
		return
	}
	go func() {
		s.publishDue()
		t := time.NewTicker(publishInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.publishDue()
			}
		}
	}()
}

// publishDue publishes every edition that is due: each UTC day that has
// ended and is not yet in the archive. A pass remembers the newest day it
// handled (published or deliberately skipped), so later passes only look
// at days that ended since; the first pass walks back through
// backfillDays, publishing the days the hive missed while it was down.
func (s *Service) publishDue() {
	now := s.now()
	today := UTCDay(now)
	yesterday := today.AddDate(0, 0, -1)

	s.publishMu.Lock()
	floor := s.publishFloor
	s.publishMu.Unlock()
	if !floor.IsZero() && !floor.Before(yesterday) {
		return // every ended day was already handled by an earlier pass
	}
	limit := today.AddDate(0, 0, -1-backfillDays)
	for day := yesterday; day.After(limit) && (floor.IsZero() || day.After(floor)); day = day.AddDate(0, 0, -1) {
		if !s.store.Has(day) {
			late := day.Before(yesterday)
			ed := s.buildDay(day, false, late)
			// A missed day the merge record says nothing about stays
			// unpublished: the archive lists the days there is an edition
			// for, and a first boot must not fill it with ninety files
			// that each say nothing happened.
			if !late || ed.GeneratedFrom > 0 {
				if err := s.store.Publish(ed); err != nil && !errors.Is(err, ErrAlreadyPublished) {
					s.log.Error("hive news publish failed", "date", ed.Date, "error", err)
				}
			}
		}
	}
	s.publishMu.Lock()
	s.publishFloor = yesterday
	s.publishMu.Unlock()
}

// HandleToday serves GET /api/hive-news: today's live front page.
func (s *Service) HandleToday(w http.ResponseWriter, r *http.Request) {
	writeEdition(w, s.Today())
}

// HandleEdition serves GET /api/hive-news/edition/{date}: one day's
// edition, exactly as it was published (today's date serves the live
// front page). A date without an edition answers 404.
func (s *Service) HandleEdition(w http.ResponseWriter, r *http.Request) {
	day, err := ParseDay(r.PathValue("date"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ed, ok := s.Edition(day)
	if !ok {
		http.Error(w, "no edition for that date", http.StatusNotFound)
		return
	}
	writeEdition(w, ed)
}

// HandleArchive serves GET /api/hive-news/archive: the list of published
// editions, newest first, each with its headline and its counts.
func (s *Service) HandleArchive(w http.ResponseWriter, r *http.Request) {
	days := s.Archive()
	if days == nil {
		days = []ArchiveDay{}
	}
	writeJSON(w, map[string]any{"days": days})
}

func writeEdition(w http.ResponseWriter, ed Edition) {
	writeJSON(w, ed)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
