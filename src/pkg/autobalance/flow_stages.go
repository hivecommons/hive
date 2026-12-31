package autobalance

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The stages Working opens into (hivecommons/hive#28911): how many items stand
// at each, how long items stay there, how long the ones there now have stood,
// and which stage takes the longest. Time on hold, blocked or waiting for a
// person is not counted, and neither are the items that stand there for that.

const (
	flowTimeWindow  = 24 * time.Hour
	flowUsualWindow = 30 * 24 * time.Hour
	// flowReadingDue is how far into an hour its first reading may be missing.
	flowReadingDue = 15 * time.Minute
	// flowTimeMinSamples is how many stays a median needs.
	flowTimeMinSamples = 3
	flowStageRecord    = "the hive's flow record"
)

// FlowStageRules are the settings of the slow stage and the old item.
type FlowStageRules struct {
	// SlowMinItems is how many items a stage must hold to be the slowest.
	SlowMinItems int
	// An item is old when it has stood OldTimes the usual time, and OldMin.
	OldTimes int
	OldMin   time.Duration
	// UsualMinDays is how many days of record "usual" needs.
	UsualMinDays int
}

// FlowStop is one stage of the list: the monitor's columns it stands for, or a
// column of the workflow when Column is set.
type FlowStop struct {
	Label  string
	Stages []string
	Column string
}

func (s FlowStop) holds(stage, column string) bool {
	if s.Column != "" {
		return s.Column == column
	}
	return slices.Contains(s.Stages, stage)
}

func flowStopOf(stops []FlowStop, stage, column string) int {
	return slices.IndexFunc(stops, func(s FlowStop) bool { return s.holds(stage, column) })
}

// FlowTime is a median time at a stage and where it is from.
type FlowTime struct {
	Minutes     float64 `json:"minutes"`
	Samples     int     `json:"samples,omitempty"`
	WindowHours int     `json:"window_hours,omitempty"`
	Record      string  `json:"record"`
}

// FlowStanding is how long an item has stood where it is.
type FlowStanding struct {
	Since time.Time
	// Idle is how much of it does not count: on hold, blocked or waiting.
	Idle time.Duration
	// Known is false when it stood there before the record saw it: it has
	// stood at least since then.
	Known bool
}

// FlowOldest is the item that has stood at a stage the longest. Times are sent,
// not ages, so an answer does not change only because time passes.
type FlowOldest struct {
	Item    string    `json:"item"`
	Since   time.Time `json:"since"`
	AtLeast bool      `json:"at_least,omitempty"`
	Opened  time.Time `json:"opened,omitzero"`
}

// FlowStage is one stage of the list.
type FlowStage struct {
	Label string `json:"label"`
	// Count is the items the hive can move there now.
	Count int `json:"count"`
	// Time is the median over the last day, Usual over the 30 days before.
	Time   *FlowTime   `json:"time,omitempty"`
	Usual  *FlowTime   `json:"usual,omitempty"`
	Oldest *FlowOldest `json:"oldest,omitempty"`
	// HalfSince is the median start among items with a known start here.
	HalfSince     time.Time     `json:"half_since,omitzero"`
	StandingCount int           `json:"standing_count,omitempty"`
	UsualStanding *FlowUsualNow `json:"usual_standing,omitempty"`
	// Age counts from opening, independently of time spent at this stop.
	Age  *FlowAge `json:"age,omitempty"`
	Slow bool     `json:"slow,omitempty"`
	Old  bool     `json:"old,omitempty"`
	// OldItems is how many items there are old, without the ones "Not moving"
	// reports. oldestOld is the oldest of them, for the sentence.
	OldItems  int `json:"old_items,omitempty"`
	oldestOld *FlowOldest
	// RunnerWait is how long a job waits for a runner, at CI. CISplit is how a
	// change's time in checks divides, where Buzzsaw reports that; it takes
	// RunnerWait's place, which says a job's wait only.
	RunnerWait *FlowWait    `json:"runner_wait,omitempty"`
	CISplit    *FlowCISplit `json:"ci_split,omitempty"`
	// In and Out are how many items came to the stage and left it in the last
	// hour, null when the record does not cover it.
	In  *int `json:"in"`
	Out *int `json:"out"`
	// UsualCount is how many usually stand there at this time of day.
	UsualCount *FlowUsualNow `json:"usual_count,omitempty"`
}

// FlowStagesView is the list, its sentence and the source of the sentence.
type FlowStagesView struct {
	Stages []FlowStage `json:"stages"`
	// Age is how old the items in work are.
	Age *FlowAge `json:"age,omitempty"`
	// Excluded counts the open items outside Working.
	Excluded int    `json:"excluded"`
	Line     string `json:"line"`
	Source   string `json:"source"`
	// UsualFrom is when "usual" can be said, zero once it is.
	UsualFrom time.Time `json:"usual_from,omitzero"`
}

// FlowAge says since when the items in work are open: the oldest, and half of
// them. A change counts from when its issue was opened.
type FlowAge struct {
	Item       string        `json:"item"`
	Opened     time.Time     `json:"opened"`
	HalfOpened time.Time     `json:"half_opened"`
	Count      int           `json:"count"`
	Usual      *FlowUsualNow `json:"usual,omitempty"`
}

type flowAgeSamples struct {
	oldest *FlowAge
	ages   []time.Duration
}

func (s *flowAgeSamples) add(it FlowItem, now time.Time) {
	if !it.Working || it.Opened.IsZero() || it.Opened.After(now) {
		return
	}
	s.ages = append(s.ages, now.Sub(it.Opened))
	if s.oldest == nil || it.Opened.Before(s.oldest.Opened) {
		s.oldest = &FlowAge{Item: flowItemName(it.Key), Opened: it.Opened}
	}
}

func (s *flowAgeSamples) median(now time.Time) *FlowAge {
	if s.oldest != nil {
		s.oldest.Count = len(s.ages)
		s.oldest.HalfOpened = now.Add(-flowMedian(s.ages)).Truncate(time.Minute)
	}
	return s.oldest
}

type flowStopStay struct {
	key   string
	stop  int
	since time.Time
	ended time.Time
	time  time.Duration
}

// flowStopStays are the ended stays at the stops. Two stays in a row at one
// stop, such as Claimed and PR in progress, are one.
func flowStopStays(f FlowFilter, stops []FlowStop, lines []FlowLine) []flowStopStay {
	type open struct {
		ended, since time.Time
		idle         time.Duration
	}
	var out []flowStopStay
	last := map[string]int{} // an item's last stay in out
	ends := map[string]open{}
	for _, line := range lines {
		if line.Kind != FlowLineStay {
			continue
		}
		stop := flowStopOf(stops, line.Stage, line.Column)
		if stop < 0 || !f.Match(line.FlowTags) {
			delete(last, line.Key)
			continue
		}
		o := open{ended: line.At, since: line.Since, idle: time.Duration(line.IdleSeconds) * time.Second}
		i, had := last[line.Key]
		if prev := ends[line.Key]; had && out[i].stop == stop && prev.ended.Equal(line.Since) {
			o.since, o.idle = prev.since, prev.idle+o.idle
		} else {
			i = len(out)
			out = append(out, flowStopStay{})
		}
		out[i] = flowStopStay{key: line.Key, stop: stop, since: o.since, ended: line.At, time: max(o.ended.Sub(o.since)-o.idle, 0)}
		last[line.Key], ends[line.Key] = i, o
	}
	return out
}

func flowMedian(v []time.Duration) time.Duration {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	mid := len(v) / 2
	if len(v)%2 == 1 {
		return v[mid]
	}
	return (v[mid-1] + v[mid]) / 2
}

func flowTimes(stays []flowStopStay, stops int, from, to time.Time) []*FlowTime {
	by := make([][]time.Duration, stops)
	for _, s := range stays {
		if s.ended.After(from) && !s.ended.After(to) {
			by[s.stop] = append(by[s.stop], s.time)
		}
	}
	out := make([]*FlowTime, stops)
	for i, v := range by {
		if len(v) >= flowTimeMinSamples {
			out[i] = &FlowTime{Minutes: flowMedian(v).Minutes(), Samples: len(v), WindowHours: int(to.Sub(from) / time.Hour), Record: flowStageRecord}
		}
	}
	return out
}

// UsualFlowTimes is the median time at each stop over the 30 days before the
// last one, nil where it is not known. from is when it can be known, zero once
// it is.
func UsualFlowTimes(f FlowFilter, stops []FlowStop, lines []FlowLine, rules FlowStageRules, now time.Time) (usual []*FlowTime, from time.Time) {
	usual = make([]*FlowTime, len(stops))
	if len(lines) == 0 {
		return usual, now.Add(time.Duration(rules.UsualMinDays) * 24 * time.Hour)
	}
	if from = lines[0].At.Add(time.Duration(rules.UsualMinDays) * 24 * time.Hour); from.After(now) {
		return usual, from
	}
	end := now.Add(-flowTimeWindow)
	return flowTimes(flowStopStays(f, stops, lines), len(stops), end.Add(-flowUsualWindow), end), time.Time{}
}

// ViewFlowStages makes the list. lines are the last day of the record, standing
// where each item has stood since, and given the times another record measured
// better than the hive's own, by stop.
func ViewFlowStages(f FlowFilter, stops []FlowStop, items []FlowItem, standing map[string]FlowStanding, lines []FlowLine, usual []*FlowTime, given map[string]FlowTime, rules FlowStageRules, now time.Time) FlowStagesView {
	v := FlowStagesView{Stages: make([]FlowStage, len(stops))}
	stays := flowStopStays(f, stops, lines)
	last := map[string]int{}
	for i, s := range stays {
		last[s.key] = i
	}
	stood := make([][]time.Duration, len(stops))
	knownStarts := make([][]time.Duration, len(stops))
	hourAgo, came := now.Add(-time.Hour), make([]int, len(stops))
	var open flowAgeSamples
	atStop := make([]flowAgeSamples, len(stops))
	for i, stop := range stops {
		v.Stages[i].Label = stop.Label
		if i < len(usual) {
			v.Stages[i].Usual = usual[i]
		}
	}
	for _, it := range items {
		if !f.Match(it.Tags) {
			continue
		}
		if !it.Working {
			v.Excluded++
		}
		open.add(it, now)
		i := flowStopOf(stops, it.Stage, it.Column)
		if i < 0 {
			continue
		}
		st := &v.Stages[i]
		at, ok := standing[it.Key]
		n, had := last[it.Key]
		joined := ok && had && stays[n].stop == i && stays[n].ended.Equal(at.Since)
		if joined {
			// It went on at the same stop, so that stay has not ended.
			stays[n].ended = time.Time{}
		} else if ok && at.Known && at.Since.After(hourAgo) {
			came[i]++
		}
		if !it.Working {
			continue
		}
		st.Count++
		atStop[i].add(it, now)
		if !ok || at.Since.IsZero() {
			continue
		}
		since := at.Since.Add(at.Idle)
		if joined {
			since = since.Add(-stays[n].time)
		}
		age := now.Sub(since)
		stood[i] = append(stood[i], age)
		if at.Known {
			knownStarts[i] = append(knownStarts[i], age)
		}
		this := &FlowOldest{Item: flowItemName(it.Key), Since: since, AtLeast: !at.Known, Opened: it.Opened}
		if st.Oldest == nil || since.Before(st.Oldest.Since) {
			st.Oldest = this
		}
		if !it.Reported && st.Usual != nil && age >= rules.OldMin && age.Minutes() > float64(rules.OldTimes)*st.Usual.Minutes {
			st.OldItems++
			st.Old = true
			if st.oldestOld == nil || since.Before(st.oldestOld.Since) {
				st.oldestOld = this
			}
		}
	}
	v.Age = open.median(now)
	if flowHourSeen(lines, now) {
		left := make([]int, len(stops))
		for _, s := range stays {
			if s.since.After(hourAgo) {
				came[s.stop]++
			}
			if s.ended.After(hourAgo) {
				left[s.stop]++
			}
		}
		for i := range v.Stages {
			v.Stages[i].In, v.Stages[i].Out = &came[i], &left[i]
		}
	}
	times := flowTimes(stays, len(stops), now.Add(-flowTimeWindow), now)
	for i := range v.Stages {
		st := &v.Stages[i]
		st.Age = atStop[i].median(now)
		if len(knownStarts[i]) > 0 {
			st.StandingCount = len(knownStarts[i])
			st.HalfSince = now.Add(-flowMedian(knownStarts[i])).Truncate(time.Minute)
		}
		if g, ok := given[st.Label]; ok {
			st.Time = &g
		} else if times[i] != nil {
			st.Time = flowTimeWithStanding(*times[i], stays, i, stood[i], now)
		}
	}
	v.say(rules, now)
	return v
}

// flowHourSeen reports whether the record has two readings in a row up to now,
// and no silence in the last hour: what moved in one was not seen. A new hour
// has a moment before its first reading.
func flowHourSeen(lines []FlowLine, now time.Time) bool {
	hour := now.UTC().Truncate(time.Hour)
	read := map[time.Time]bool{}
	for _, line := range lines {
		if line.Kind == FlowLineGap && line.At.After(now.Add(-time.Hour)) {
			return false
		}
		if line.Kind == FlowLineRead {
			read[line.At.UTC().Truncate(time.Hour)] = true
		}
	}
	if !read[hour] && now.Sub(hour) < flowReadingDue {
		hour = hour.Add(-time.Hour)
	}
	return read[hour] && read[hour.Add(-time.Hour)]
}

// flowTimeWithStanding counts what stands longer than the median too. A stage
// nothing gets out of would look fast otherwise.
func flowTimeWithStanding(t FlowTime, stays []flowStopStay, stop int, stood []time.Duration, now time.Time) *FlowTime {
	var all []time.Duration
	for _, s := range stays {
		if s.stop == stop && s.ended.After(now.Add(-flowTimeWindow)) {
			all = append(all, s.time)
		}
	}
	for _, age := range stood {
		if age.Minutes() > t.Minutes {
			all = append(all, age)
		}
	}
	t.Minutes, t.Samples = flowMedian(all).Minutes(), len(all)
	return &t
}

// say marks the slowest stage and words it. An old item in another stage is
// said too, so it does not hide behind a busy one.
func (v *FlowStagesView) say(rules FlowStageRules, now time.Time) {
	slow, most := -1, -1
	for i, st := range v.Stages {
		if st.Count < rules.SlowMinItems {
			continue
		}
		if st.Time != nil && (slow < 0 || st.Time.Minutes > v.Stages[slow].Time.Minutes) {
			slow = i
		}
		if most < 0 || st.Count > v.Stages[most].Count {
			most = i
		}
	}
	var line, source []string
	switch {
	case slow >= 0:
		st := &v.Stages[slow]
		st.Slow = true
		text := fmt.Sprintf("%s takes the longest: %s each, %s there now", st.Label, flowAbout(st.Time.Minutes), flowCount(st.Count, "item", "items"))
		source = append(source, st.Time.words(st.Label))
		if st.Usual != nil {
			text += ", usual is " + flowDuration(st.Usual.Minutes)
			source = append(source, "Usual: "+st.Usual.words(st.Label))
		}
		line = append(line, text+".")
	case most >= 0:
		st := v.Stages[most]
		line = append(line, fmt.Sprintf("%s holds the most: %s. How long they take is not known yet.", st.Label, flowCount(st.Count, "item", "items")))
		source = append(source, "Rows the hive can move now, from the activity monitor.")
	}
	old := -1
	for i, st := range v.Stages {
		if st.Old && i != slow && (old < 0 || now.Sub(st.oldestOld.Since).Minutes()/max(st.Usual.Minutes, 1) > now.Sub(v.Stages[old].oldestOld.Since).Minutes()/max(v.Stages[old].Usual.Minutes, 1)) {
			old = i
		}
	}
	if old >= 0 {
		st, atLeast := v.Stages[old], ""
		if st.oldestOld.AtLeast {
			atLeast = "at least "
		}
		line = append(line, fmt.Sprintf("One item in %s has waited %s%s, usual is %s.", st.Label, atLeast, flowDuration(now.Sub(st.oldestOld.Since).Minutes()), flowDuration(st.Usual.Minutes)))
		source = append(source, fmt.Sprintf("It is %s, one of %s in %s, from %s. Usual: %s", st.oldestOld.Item, flowCount(st.Count, "item", "items"), st.Label, flowStageRecord, st.Usual.words(st.Label)))
	}
	v.Line, v.Source = strings.Join(line, " "), strings.Join(source, " ")
}

func (t FlowTime) words(label string) string {
	of := "a median"
	if t.Samples > 0 {
		of = "median of " + flowCount(t.Samples, "stay", "stays")
	}
	return fmt.Sprintf("%s in %s, %s%s, from %s.", flowDuration(t.Minutes), label, of, flowWindow(t.WindowHours), t.Record)
}

func flowWindow(hours int) string {
	switch {
	case hours > 24 && hours%24 == 0:
		return fmt.Sprintf(" over %d days", hours/24)
	case hours > 0:
		return fmt.Sprintf(" in the last %d hours", hours)
	}
	return ""
}

// flowItemName words a record key: acme/console/pr#12 is change 12 of
// acme/console.
func flowItemName(key string) string {
	at := strings.LastIndex(key, "/")
	kind, number, ok := strings.Cut(key[at+1:], "#")
	if at < 0 || !ok {
		return key
	}
	if kind == "pr" {
		kind = "change"
	}
	return kind + " " + number + " of " + key[:at]
}

func flowAbout(minutes float64) string {
	if minutes < 0.5 {
		return flowDuration(minutes)
	}
	return "about " + flowDuration(minutes)
}

func flowDuration(minutes float64) string {
	switch m := int(minutes + 0.5); {
	case m < 1:
		return "under 1 minute"
	case m < 60:
		return flowCount(m, "minute", "minutes")
	case m < 48*60:
		return flowCount((m+30)/60, "hour", "hours")
	default:
		return flowCount((m+12*60)/(24*60), "day", "days")
	}
}

// flowBareMinutes is the count of minutes without its unit, for saying a whole
// beside the parts it divides into: the parts say the unit, so the whole does
// not say it again (hivecommons/hive#28911). Under a minute keeps the words,
// because a bare "0" is not a time.
func flowBareMinutes(minutes float64) string {
	if m := int(minutes + 0.5); m >= 1 {
		return fmt.Sprintf("%d", m)
	}
	return flowDuration(minutes)
}

// Standing is where the items on the board stand since when.
func (f *FlowRecorder) Standing() map[string]FlowStanding {
	out := map[string]FlowStanding{}
	if f == nil {
		return out
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, stay := range f.state.Items {
		out[key] = FlowStanding{Since: stay.Since, Idle: stay.Idle, Known: stay.Known}
	}
	return out
}
