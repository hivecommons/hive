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
	day       = 24 * time.Hour
	// imageBudget bounds all picture downloads of one edition.
	imageBudget = 2 * time.Minute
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
	// Writer, when set, words the stories with a model before the edition
	// is stored. It is asked only for an edition that is about to be
	// published, so a stored edition is never written again.
	Writer func() *Writer
	Now    func() time.Time
	Logger *slog.Logger
	// Images and Limits, when set, give stories their real pictures before
	// the edition is stored (hivecommons/hive#28915).
	Images ImageSource
	Limits func() ImageLimits
	// GenerateImage and ImageModelSettings, when enabled, make optional
	// illustrations for public stories without a real picture (#28916).
	GenerateImage      ImageGenerator
	ImageModelSettings func() ImageModelSettings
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
	today := now.In(loc)
	due := dueOn(today, 0, s)
	if due.After(now) {
		due = dueOn(today, -1, s)
	}
	return due
}

// dueOn is the time an edition is due, days after the date of t, in t's zone. It goes by the calendar, so every caller gets the same instant
// for the same day, also around a clock change.
func dueOn(t time.Time, days int, s Settings) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day()+days, 0, int(s.PublishAt/time.Minute), 0, 0, t.Location())
}

// windowStart is where the edition that is due at end begins. A window of
// whole days begins when the edition that many days earlier was due, so the
// editions follow each other without a gap or an overlap on the days the
// clock changes, which have 23 or 25 hours.
func windowStart(end time.Time, s Settings) time.Time {
	if s.Window%day == 0 {
		return dueOn(end, -int(s.Window/day), s)
	}
	return end.Add(-s.Window)
}

// NextDue is when the next edition is due after now.
func NextDue(now time.Time, s Settings) time.Time {
	return dueOn(lastDue(now, s), 1, s)
}

// OnDemand makes an edition for a window a reader picked. It never touches
// the Store, so it is not archived and no published edition changes. ok is
// false while the hive has just started and does not know its open work yet.
// A window that ended a while ago says nothing about open work, like a
// missed day.
func (p *Publisher) OnDemand(ctx context.Context, start, end time.Time) (e Edition, ok bool) {
	set := p.Settings()
	loc := set.Location
	if loc == nil {
		loc = time.UTC
	}
	now := p.Now()
	late := now.Sub(end) > lateAfter
	c, ok := p.Collect(ctx, start, end, !late)
	if !ok {
		return Edition{}, false
	}
	// The last instant inside the window names the day, so a window ending
	// at midnight is dated by the day it covers.
	date := end.Add(-time.Nanosecond).In(loc).Format(DateLayout)
	return Build(Input{Date: date, Start: start, End: end, Now: now, Repos: c.Repos, Items: c.Items, Late: late, OnDemand: true}), true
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
		end := dueOn(due, -back, set)
		date := end.Format(DateLayout)
		if p.Store.Has(date) {
			continue
		}
		start := windowStart(end, set)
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
		if p.Writer != nil {
			e = p.Writer().Write(ctx, e)
		}
		if p.Limits != nil {
			attachCtx, cancel := context.WithTimeout(ctx, imageBudget)
			Attach(attachCtx, &e, p.Images, p.Store, p.Limits(), c.Repos)
			cancel()
		}
		if p.ImageModelSettings != nil && p.GenerateImage != nil {
			if imSet := p.ImageModelSettings(); imSet.Enabled {
				var lim ImageLimits
				if p.Limits != nil {
					lim = p.Limits()
				}
				genCtx, cancel := context.WithTimeout(ctx, imageBudget)
				AttachGenerated(genCtx, &e, p.GenerateImage, p.Store, imSet, lim, c.Repos)
				cancel()
			}
		}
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
