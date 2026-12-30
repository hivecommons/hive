package hivenews

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// DefaultCatchUpDays bounds how far back the publisher fills missed
// editions. It matches the merged ledger's 90-day retention, the merge
// record the hive already keeps, so a hive that was down or newly installed
// republishes its whole remembered past and nothing older (#28901:
// "it publishes the missed days when it is back, from the merge record it
// already keeps").
const DefaultCatchUpDays = 90

// DaySource returns the items of one UTC day (the [start, start+24h)
// window) for the publisher to sum up. The dashboard wires it to the
// merged ledger's Since; a code host that cannot give more than titles
// still works, because the builder only needs what the ledger holds.
type DaySource func(day time.Time) []Item

// CatchUpOptions carries the archive-wide facts every edition the
// catch-up builds needs: the repositories the hive manages (so each is
// named in its own section) and the public-repo test (so Sources records
// which repos are private).
type CatchUpOptions struct {
	// LookbackDays bounds the fill; <= 0 or > DefaultCatchUpDays means
	// DefaultCatchUpDays.
	LookbackDays int
	// Repos lists every managed repository (owner/name).
	Repos []string
	// IsPublic is the hive's public-repo test; nil means nothing is known
	// to be public.
	IsPublic func(repo string) bool
}

// CatchUp publishes an edition for every completed UTC day in the
// lookback window that has at least one item and no edition yet. Days
// without items get no edition (nothing to sum up); a day whose items
// arrive after its edition was published is never rewritten — a later
// correction is a new story in a later edition. Already-published days are
// skipped, so a re-run after a crash changes nothing.
//
// Days are walked oldest first so the archive fills in reading order. It
// returns the dates it published.
func CatchUp(ctx context.Context, store *Store, source DaySource, now time.Time, opts CatchUpOptions) ([]string, error) {
	if store == nil {
		return nil, fmt.Errorf("hive news: nil store")
	}
	if source == nil {
		return nil, fmt.Errorf("hive news: nil day source")
	}
	lookback := opts.LookbackDays
	if lookback <= 0 || lookback > DefaultCatchUpDays {
		lookback = DefaultCatchUpDays
	}
	today := UTCDayStart(now)
	// The lookback covers the `lookback` completed days ending yesterday.
	first := today.AddDate(0, 0, -lookback)
	var published []string
	for day := first; day.Before(today); day = day.AddDate(0, 0, 1) {
		if err := ctx.Err(); err != nil {
			return published, err
		}
		date := day.Format("2006-01-02")
		if store.Has(date) {
			continue
		}
		items := source(day)
		if len(items) == 0 {
			continue
		}
		edition, err := Build(BuildOptions{
			Date:        date,
			GeneratedAt: now,
			Items:       items,
			Repos:       opts.Repos,
			IsPublic:    opts.IsPublic,
		})
		if err != nil {
			return published, fmt.Errorf("hive news: building %s: %w", date, err)
		}
		if err := store.Publish(edition); err != nil {
			// Another writer won the race to publish this day; that is
			// success for the archive, not an error.
			if err == ErrAlreadyPublished {
				continue
			}
			return published, fmt.Errorf("hive news: publishing %s: %w", date, err)
		}
		published = append(published, date)
	}
	return published, nil
}

// CatchUpWithLogging is CatchUp with a one-line summary log; errors are
// logged (with what was published before them) rather than killing the
// caller's loop, so the next tick tries again.
func CatchUpWithLogging(ctx context.Context, logger *slog.Logger, store *Store, source DaySource, now time.Time, opts CatchUpOptions) {
	if logger == nil {
		logger = slog.Default()
	}
	published, err := CatchUp(ctx, store, source, now, opts)
	if err != nil {
		logger.Warn("hive news catch-up stopped", "published", len(published), "error", err)
		return
	}
	if len(published) > 0 {
		logger.Info("hive news catch-up published editions", "editions", len(published),
			"oldest", published[0], "newest", published[len(published)-1])
	}
}
