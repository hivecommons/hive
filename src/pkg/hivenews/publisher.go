package hivenews

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

const (
	// settleDelay is how long after its hour an edition is made, so merges
	// from the last minutes have reached the hive's records.
	settleDelay = 10 * time.Minute
	// catchUpDays is how many missed days are published after a pause.
	catchUpDays = 7
	// checkEvery is how often the publisher looks whether one is due.
	checkEvery = 5 * time.Minute
	// lateAfter is how long after its hour an edition can still say what is
	// open "now" and mean its own day.
	lateAfter = 12 * time.Hour
)

// Settings are the owner's choices, read before every edition.
type Settings struct {
	Enabled bool
	// PublishAt is the time of day an edition is due, since midnight.
	PublishAt time.Duration
	// Window is the period an edition covers.
	Window time.Duration
	// Location is the zone PublishAt and the edition's date are in.
	Location *time.Location
}

// Collected is what the caller's records hold for a window.
type Collected struct {
	Repos []Repo
	Items []Item
}

// Publisher makes the editions that are due.
type Publisher struct {
	Store    *Store
	Settings func() Settings
	// Collect returns the records for a window. When withOpen is false only
	// merged items are wanted. ok is false while the hive has just started
	// and does not know its open work yet; the edition then waits.
	Collect func(ctx context.Context, start, end time.Time, withOpen bool) (c Collected, ok bool)
	Now     func() time.Time
	Logger  *slog.Logger
}

// Run publishes what is due until ctx ends.
func (p *Publisher) Run(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.PublishDue(ctx)
		}
	}
}

// lastDue is the newest time an edition was due at or before now.
func lastDue(now time.Time, s Settings) time.Time {
	loc := s.Location
	if loc == nil {
		loc = time.UTC
	}
	n := now.In(loc)
	minutes := int(s.PublishAt / time.Minute)
	due := time.Date(n.Year(), n.Month(), n.Day(), 0, minutes, 0, 0, loc)
	if due.After(now) {
		due = time.Date(n.Year(), n.Month(), n.Day()-1, 0, minutes, 0, 0, loc)
	}
	return due
}

// NextDue is when the next edition is due after now.
func NextDue(now time.Time, s Settings) time.Time {
	d := lastDue(now, s)
	return time.Date(d.Year(), d.Month(), d.Day()+1, d.Hour(), d.Minute(), 0, 0, d.Location())
}

// PublishDue publishes the newest due edition and the days missed before
// it, and returns the dates it published.
func (p *Publisher) PublishDue(ctx context.Context) []string {
	set := p.Settings()
	if !set.Enabled || set.Window <= 0 {
		return nil
	}
	now := p.Now()
	due := lastDue(now.Add(-settleDelay), set)
	var published []string
	// back 0 is the due day's own edition, missed with the rest when the
	// hive was off through its hour, so the range reaches catchUpDays days
	// before it: a pause of that many full days is made up whole.
	for back := range catchUpDays + 1 {
		if ctx.Err() != nil {
			break
		}
		end := time.Date(due.Year(), due.Month(), due.Day()-back, due.Hour(), due.Minute(), 0, 0, due.Location())
		date := end.Format(DateLayout)
		if p.Store.Has(date) {
			continue
		}
		start := end.Add(-set.Window)
		late := now.Sub(end) > lateAfter
		c, ok := p.Collect(ctx, start, end, !late)
		if !ok {
			return published
		}
		// A missed day nothing is known about is left out: a hive that was
		// just set up has no history to print.
		if late && len(c.Items) == 0 {
			continue
		}
		e := Build(Input{Date: date, Start: start, End: end, Now: now, Repos: c.Repos, Items: c.Items, Late: late})
		switch err := p.Store.Publish(e); {
		case errors.Is(err, ErrPublished):
		case err != nil:
			p.Logger.Warn("hive news: edition not published", "date", date, "error", err)
			return published
		default:
			p.Logger.Info("hive news: edition published", "date", date, "items", e.GeneratedFrom, "stories", len(e.Stories), "late", late)
			published = append(published, date)
		}
	}
	return published
}
