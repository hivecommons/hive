package autobalance

import (
	"time"
)

// What is usual for the card's four figures (hivecommons/hive#28911): the
// average of the last 30 days at the same time of day, the hour and the one on
// each side of it, without the last day. A hive has a daily rhythm, and against
// a plain average every night would read "below usual". An hour that is not on
// record is left out, never counted as 0.

const (
	flowMergeRecord  = "the hive's record of merges"
	flowDayHours     = 24
	flowUsualReaches = 1 // hours on each side
)

// FlowUsual is the usual value for each hour of the day, in UTC.
type FlowUsual struct {
	byHour [flowDayHours]*float64
	days   [flowDayHours]int
	hours  [flowDayHours]int
	record string
	// from is when it can be known, zero when nothing is on record.
	from time.Time
}

// FlowUsualNow is what is usual at one moment, as the page gets it.
type FlowUsualNow struct {
	// Value is null while it is not known, and From then says when it is.
	Value  *float64  `json:"value"`
	From   time.Time `json:"from,omitzero"`
	Days   int       `json:"days,omitempty"`
	Hours  int       `json:"hours,omitempty"`
	Record string    `json:"record,omitempty"`
	// Series is the usual for each of the last 24 clock hours, newest last.
	Series []*float64 `json:"series,omitempty"`
}

// Current gives just this hour's comparison, for ages and stage counts.
func (u FlowUsual) Current(now time.Time) FlowUsualNow {
	h := now.UTC().Hour()
	out := FlowUsualNow{Value: u.byHour[h], Days: u.days[h], Hours: u.hours[h], Record: u.record}
	if out.Value == nil && u.from.After(now) {
		out.From = u.from
	}
	return out
}

// At adds the series for a figure's chart.
func (u FlowUsual) At(now time.Time) FlowUsualNow {
	out := u.Current(now)
	if out.Value == nil {
		return out
	}
	hour := now.UTC().Truncate(time.Hour)
	for i := flowDayHours - 1; i >= 0; i-- {
		out.Series = append(out.Series, u.byHour[hour.Add(-time.Duration(i)*time.Hour).Hour()])
	}
	return out
}

// FlowUsuals holds the four figures and the count at each stop. Age is the
// median age in minutes of the work Open and Working share. StopAges and
// Standing are the medians since opening and since reaching each stop.
type FlowUsuals struct {
	Produced, Open, Working, Merged FlowUsual
	Stops                           []FlowUsual
	Age                             FlowUsual
	StopAges, Standing              []FlowUsual
}

// flowHourly is a number for each clock hour on record.
type flowHourly map[time.Time]float64

func (h flowHourly) usual(record string, minDays int, now time.Time) FlowUsual {
	u := FlowUsual{record: record}
	end := now.UTC().Add(-flowTimeWindow).Truncate(time.Hour)
	start := end.Add(-flowUsualWindow)
	var first time.Time
	var sum [flowDayHours]float64
	days := [flowDayHours]map[string]bool{}
	for at, v := range h {
		if first.IsZero() || at.Before(first) {
			first = at
		}
		if at.Before(start) || !at.Before(end) {
			continue
		}
		for d := -flowUsualReaches; d <= flowUsualReaches; d++ {
			i := (at.Hour() + d + flowDayHours) % flowDayHours
			sum[i] += v
			u.hours[i]++
			if days[i] == nil {
				days[i] = map[string]bool{}
			}
			days[i][at.Format(flowRecordDay)] = true
		}
	}
	if first.IsZero() {
		return u
	}
	u.from = first.Add(time.Duration(minDays) * flowDayHours * time.Hour)
	if u.from.After(now) {
		return u
	}
	for i := range u.byHour {
		u.days[i] = len(days[i])
		// The last day is on record and not in the average.
		if u.hours[i] > 0 && u.days[i] >= minDays-1 {
			mean := sum[i] / float64(u.hours[i])
			u.byHour[i] = &mean
		}
	}
	return u
}

// One median per observed hour. Empty groups, old count-only records and
// timestamps the hive never saw contribute no sample, even for a known hour.
type flowAgeHours map[time.Time][]time.Duration

func (h flowAgeHours) usual(minDays int, now time.Time) FlowUsual {
	medians := flowHourly{}
	days := map[string]bool{}
	start := now.Add(-flowUsualWindow - flowTimeWindow).Truncate(time.Hour)
	for at, ages := range h {
		if at.Before(start) || at.After(now) {
			continue
		}
		medians[at] = flowMedian(ages).Minutes()
		days[at.Format(flowRecordDay)] = true
	}
	u := medians.usual(flowStageRecord, minDays, now)
	// A gap in the excluded day cannot stand in for a recorded day.
	if len(days) < minDays {
		return FlowUsual{from: u.from, record: u.record}
	}
	return u
}

func (h flowAgeHours) add(hour time.Time, seconds int64) {
	if seconds >= 0 {
		h[hour] = append(h[hour], time.Duration(seconds)*time.Second)
	}
}

// UsualFlow is what is usual for one filter. lines are the whole record, and
// merged the merges of the same time.
func UsualFlow(f FlowFilter, stops []FlowStop, lines []FlowLine, merged []FlowEvent, minDays int, now time.Time) FlowUsuals {
	now = now.UTC()
	open, working, atStop := flowHourly{}, flowHourly{}, make([]flowHourly, len(stops))
	ages := flowAgeHours{}
	openedAtStop, standing := make([]flowAgeHours, len(stops)), make([]flowAgeHours, len(stops))
	for i := range atStop {
		atStop[i] = flowHourly{}
		openedAtStop[i], standing[i] = flowAgeHours{}, flowAgeHours{}
	}
	tags := map[string]FlowTags{}
	var opened []FlowEvent
	var openedFrom, began time.Time
	noted := map[string]bool{}
	for _, line := range lines {
		if line.Kind == FlowLineOpened {
			if openedFrom.IsZero() {
				openedFrom = line.At
			}
			if !noted[line.Key] {
				noted[line.Key] = true
				opened = append(opened, FlowEvent{Key: line.Key, Repo: line.Repo, At: line.Since})
			}
			continue
		}
		if line.Key != "" {
			tags[line.Key] = line.FlowTags
		}
		if line.Kind != FlowLineRead {
			continue
		}
		if began.IsZero() {
			began = line.At
		}
		hour := line.At.UTC().Truncate(time.Hour)
		// A reading makes its hour known, for every filter.
		open[hour] += 0
		working[hour] += 0
		for i := range atStop {
			atStop[i][hour] += 0
		}
		if !f.Match(line.FlowTags) {
			continue
		}
		open[hour] += float64(line.Count)
		if !line.Working {
			continue
		}
		working[hour] += float64(line.Count)
		i := flowStopOf(stops, line.Stage, line.Column)
		if i >= 0 {
			atStop[i][hour] += float64(line.Count)
		}
		if line.Ages == nil {
			continue
		}
		for _, seconds := range line.Ages.Opened {
			ages.add(hour, seconds)
			if i >= 0 {
				openedAtStop[i].add(hour, seconds)
			}
		}
		if i < 0 {
			continue
		}
		for _, sample := range line.Ages.Standing {
			seconds := sample.Seconds
			if prev := sample.Previous; prev != nil && stops[i].holds(prev.Stage, prev.Column) {
				seconds += prev.Seconds
			}
			standing[i].add(hour, seconds)
		}
	}
	count := func(events []FlowEvent, from time.Time) flowHourly {
		out := flowHourly{}
		if from.IsZero() || !f.repoOnly() && began.IsZero() {
			return out
		}
		if !f.repoOnly() && began.After(from) {
			from = began // without tags nothing can be told apart
		}
		// The first hour is not whole.
		for h := from.UTC().Truncate(time.Hour).Add(time.Hour); h.Before(now); h = h.Add(time.Hour) {
			out[h] = 0
		}
		for _, e := range events {
			t, told := tags[e.Key]
			if f.repoOnly() {
				t, told = FlowTags{Repo: e.Repo}, true
			}
			hour := e.At.UTC().Truncate(time.Hour)
			if _, known := out[hour]; known && told && f.Match(t) {
				out[hour]++
			}
		}
		return out
	}
	var mergedFrom time.Time
	for _, e := range merged {
		if mergedFrom.IsZero() || e.At.Before(mergedFrom) {
			mergedFrom = e.At
		}
	}
	u := FlowUsuals{
		Produced: count(opened, openedFrom).usual(flowStageRecord, minDays, now),
		Open:     open.usual(flowStageRecord, minDays, now),
		Working:  working.usual(flowStageRecord, minDays, now),
		Merged:   count(merged, mergedFrom).usual(flowMergeRecord, minDays, now),
		Age:      ages.usual(minDays, now),
	}
	for i, h := range atStop {
		u.Stops = append(u.Stops, h.usual(flowStageRecord, minDays, now))
		u.StopAges = append(u.StopAges, openedAtStop[i].usual(minDays, now))
		u.Standing = append(u.Standing, standing[i].usual(minDays, now))
	}
	return u
}

// NoteOpened keeps when an issue was opened. The flow history forgets it after
// two days, and an issue closed at once never stands on the board.
func (f *FlowRecorder) NoteOpened(e FlowEvent, now time.Time) {
	if f == nil || f.dir == "" || e.Key == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addLocked(FlowLine{At: now.UTC(), Kind: FlowLineOpened, FlowTags: FlowTags{Repo: e.Repo}, Key: e.Key, Since: e.At.UTC()})
}
