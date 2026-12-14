package knowledge

import (
	"strings"
	"time"
)

// Knowledge aging (#23961). An approved entry is primed into agent kicks as
// fact. Once its provenance time is older than the primer's max age it stops
// being primed as fact: it stays in the store and in search, and the kick
// lists it under a re-verification heading instead. The clock is the one the
// confidence score already reads (confidenceTime): the frontmatter
// `verified_at:` / `synthesized:` / `imported:` / `synced:` date, else the
// file (or, for a git source, last-commit) time.

// DefaultPrimerMaxAgeDays is the age past which an entry is no longer primed
// as fact when knowledge.primer.max_age_days is unset. It is the boundary of
// the oldest freshness bucket the confidence score uses (">365d"), the only
// bucket that already lowers an entry's confidence.
const DefaultPrimerMaxAgeDays = 365

// maxAgedSurfaced bounds how many aged entries one kick lists for
// re-verification, so a large stale stock cannot crowd the primer.
const maxAgedSurfaced = 5

const dayDuration = 24 * time.Hour

// MaxAge returns the age past which a fact is no longer primed as fact. Zero
// MaxAgeDays selects DefaultPrimerMaxAgeDays; a negative value turns aging off
// and MaxAge returns 0.
func (c PrimerConfig) MaxAge() time.Duration {
	return maxAgeFromDays(c.MaxAgeDays)
}

func maxAgeFromDays(days int) time.Duration {
	switch {
	case days < 0:
		return 0
	case days == 0:
		days = DefaultPrimerMaxAgeDays
	}
	return time.Duration(days) * dayDuration
}

// FreshAt returns the time f's freshness is measured from: the later of its
// stored provenance time (Fact.ProvenanceAt) and an owner re-verification
// recorded for its id in the retirement store. Zero means unknown.
func FreshAt(f Fact) time.Time {
	at := f.ProvenanceAt
	if v := retirements.verifiedAt(f.Slug); v.After(at) {
		at = v
	}
	return at
}

// IsAged reports whether f's provenance time is older than maxAge at now. An
// entry with unknown freshness (no source date and no file time, or a git
// source without history) is never aged, matching the confidence score's
// "no bonus and no penalty" rule. maxAge 0 disables aging.
func IsAged(f Fact, maxAge time.Duration, now time.Time) bool {
	if maxAge <= 0 {
		return false
	}
	at := FreshAt(f)
	return !at.IsZero() && now.Sub(at) > maxAge
}

// splitAged partitions facts into those primed as fact and those past maxAge,
// preserving order in both.
func splitAged(facts []Fact, maxAge time.Duration, now time.Time) (fresh, aged []Fact) {
	if maxAge <= 0 {
		return facts, nil
	}
	fresh = make([]Fact, 0, len(facts))
	for _, f := range facts {
		if IsAged(f, maxAge, now) {
			aged = append(aged, f)
			continue
		}
		fresh = append(fresh, f)
	}
	return fresh, aged
}

// StaleCount counts this store's approved entries that no longer reach kicks
// as fact: those retired by the retirement store and those past maxAge. The
// dashboard's Knowledge view sums it as the "Stale" stat.
func (s *FileStore) StaleCount(maxAge time.Duration, now time.Time) int {
	s.refreshIfStale()
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, p := range s.pages {
		if resolveLifecycleState(p.State, p.Status, p.SupersededBy) != StateApproved {
			continue
		}
		if retirements.retired(p.Slug) {
			n++
			continue
		}
		if IsAged(Fact{Slug: p.Slug, ProvenanceAt: p.freshAt()}, maxAge, now) {
			n++
		}
	}
	return n
}

// freshAt is the page's provenance time: the frontmatter source date when
// present, else the file (or last-commit) time. It is confidenceTime for the
// page, so aging and the confidence freshness bucket share one clock.
func (p filePage) freshAt() time.Time {
	if !p.SourceDate.IsZero() {
		return p.SourceDate
	}
	return p.ModTime
}

// parseVerifiedAt reads a `verified_at:` value: RFC 3339, or a bare
// YYYY-MM-DD date for hand-written entries.
func parseVerifiedAt(value string) (time.Time, bool) {
	value = strings.Trim(strings.TrimSpace(value), "\"'")
	if ts, err := time.Parse(time.RFC3339, value); err == nil {
		return ts, true
	}
	if ts, err := time.Parse(time.DateOnly, value); err == nil {
		return ts, true
	}
	return time.Time{}, false
}
