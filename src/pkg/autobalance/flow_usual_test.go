package autobalance

import (
	"testing"
	"time"
)

// What is usual for the figures (hivecommons/hive#28911).

var usualAt = time.Date(2026, 12, 31, 21, 30, 0, 0, time.UTC)

// board is one reading each hour for days, with n(hour) items in CI. Hours in
// skip have none.
func board(days int, n func(hour int) int, skip func(time.Time) bool) []FlowLine {
	var out []FlowLine
	for t := usualAt.AddDate(0, 0, -days); t.Before(usualAt); t = t.Add(time.Hour) {
		if skip == nil || !skip(t) {
			out = append(out, FlowLine{At: t, Kind: FlowLineRead, FlowTags: FlowTags{Repo: "acme/console"}, Stage: "CI", Working: true, Count: n(t.Hour())})
		}
	}
	return out
}

func TestUsualIsTheSameTimeOfDay(t *testing.T) {
	// Busy at 20 to 22, quiet else. The last day is far off and not counted.
	busy := func(h int) int {
		if h >= 20 && h <= 22 {
			return h
		}
		return 2
	}
	lines := board(30, busy, nil)
	for i := range lines {
		if usualAt.Sub(lines[i].At) < 24*time.Hour {
			lines[i].Count = 900
		}
	}
	u := UsualFlow(FlowFilter{}, stageStops, lines, nil, 7, usualAt)
	got := u.Open.At(usualAt)
	if got.Value == nil || *got.Value < 20.9 || *got.Value > 21.1 || got.Days < 28 || got.Record != flowStageRecord || !got.From.IsZero() {
		t.Fatalf("at 21:30: %+v, want 21", got)
	}
	if len(got.Series) != 24 || *got.Series[23] != *got.Value || *got.Series[12] != 2 {
		t.Errorf("series = %v", got.Series)
	}
	if v := u.Stops[1].At(usualAt).Value; v == nil || *v != *got.Value {
		t.Errorf("CI = %v", v)
	}
	if v := u.Stops[2].At(usualAt).Value; v == nil || *v != 0 {
		t.Errorf("Review = %v, want 0: it was read and empty", v)
	}
	if v := UsualFlow(FlowFilter{Repo: "acme/docs"}, stageStops, lines, nil, 7, usualAt).Open.At(usualAt).Value; v == nil || *v != 0 {
		t.Errorf("another repository = %v", v)
	}
	// Across midnight the hours on both sides count.
	midnight := time.Date(2026, 12, 31, 0, 10, 0, 0, time.UTC)
	late := board(30, func(h int) int { return map[int]int{23: 30, 0: 60, 1: 90}[h] }, nil)
	if v := UsualFlow(FlowFilter{}, nil, late, nil, 7, midnight).Open.At(midnight).Value; v == nil || *v < 59 || *v > 61 {
		t.Errorf("at midnight = %v, want 60", v)
	}
}

func TestUsualNeedsItsDays(t *testing.T) {
	ten := func(int) int { return 10 }
	if got := UsualFlow(FlowFilter{}, nil, board(6, ten, nil), nil, 7, usualAt).Open.At(usualAt); got.Value != nil || !got.From.Equal(usualAt.Truncate(time.Hour).AddDate(0, 0, 1)) || got.Series != nil {
		t.Errorf("6 days: %+v, want none until tomorrow", got)
	}
	if got := UsualFlow(FlowFilter{}, nil, board(7, ten, nil), nil, 7, usualAt).Open.At(usualAt); got.Value == nil || *got.Value != 10 {
		t.Errorf("7 days: %+v", got)
	}
	// Hours nobody recorded are left out, not 0.
	gaps := board(30, ten, func(at time.Time) bool { return at.Hour() == 20 || at.Day()%3 == 0 })
	if got := UsualFlow(FlowFilter{}, nil, gaps, nil, 7, usualAt).Open.At(usualAt); got.Value == nil || *got.Value != 10 || got.Days > 21 {
		t.Errorf("with gaps: %+v, want 10", got)
	}
	if got := UsualFlow(FlowFilter{}, nil, nil, nil, 7, usualAt).Open.At(usualAt); got.Value != nil || !got.From.IsZero() {
		t.Errorf("no record: %+v", got)
	}
}

func TestUsualAgeUsesHourlyMediansOfMatchingWork(t *testing.T) {
	tags := FlowTags{Repo: "acme/console", Workflow: "default", EndUser: true, Author: FlowAuthorHive}
	f := FlowFilter{Repo: "acme/console", Workflow: "default", For: FlowForEndUser, Author: FlowAuthorHive}
	var lines []FlowLine
	for day := 7; day >= 0; day-- {
		if day == 1 {
			continue // the missing day contributes neither age nor zero
		}
		h := usualAt.AddDate(0, 0, -day)
		// 20:00 has three matching items, split across stages. Their median
		// is 20 minutes, not the mean of two group medians. 21:00 has one.
		read := func(at time.Time, stage string, ages ...int64) FlowLine {
			return FlowLine{At: at, Kind: FlowLineRead, FlowTags: tags, Stage: stage, Working: true, Count: len(ages), Ages: &flowReadAges{Opened: ages}}
		}
		progress := read(h, "PR in progress", 2400)
		progress.Ages.Standing = []flowStandingAge{{Seconds: 600, Previous: &flowPrior{Stage: "Claimed", Seconds: 300}}}
		other := read(h, "CI", 9000)
		other.Author = FlowAuthorContributor
		lines = append(lines,
			read(h.Add(-time.Hour), "Claimed", 600, 1200),
			read(h.Add(-time.Hour), "Review", 6000),
			progress, other,
			FlowLine{At: h, Kind: FlowLineRead, FlowTags: tags, Stage: "CI", Count: 1},
			FlowLine{At: h.Add(time.Hour), Kind: FlowLineRead, FlowTags: tags, Stage: "CI", Working: true, Count: 1}, // old record
		)
	}
	u := UsualFlow(f, stageStops, lines, nil, 7, usualAt)
	if got := u.Age.Current(usualAt); got.Value == nil || *got.Value != 30 || got.Hours != 12 || got.Days != 6 || got.Series != nil {
		t.Errorf("work: %+v, want 30 minutes over 12 readings", got)
	}
	if got := u.StopAges[0].Current(usualAt); got.Value == nil || *got.Value != 27.5 {
		t.Errorf("opened: %+v, want the average of 15 and 40 minutes", got)
	}
	if got := u.Standing[0].Current(usualAt); got.Value == nil || *got.Value != 15 || got.Hours != 6 {
		t.Errorf("standing: %+v, want 10 minutes plus 5 at the same stop", got)
	}
	if got := u.StopAges[1].Current(usualAt); got.Value != nil {
		t.Errorf("CI: %+v, want no samples for this choice", got)
	}
	if got := UsualFlow(FlowFilter{Repo: "acme/other"}, stageStops, lines, nil, 7, usualAt).Age.Current(usualAt); got.Value != nil {
		t.Errorf("another repository: %+v", got)
	}
	if got := UsualFlow(f, stageStops, lines[6:], nil, 7, usualAt).Age.Current(usualAt); got.Value != nil || got.From.IsZero() {
		t.Errorf("six days: %+v, want no usual yet", got)
	}
	if got := UsualFlow(f, stageStops, lines[:len(lines)-6], nil, 7, usualAt).Age.Current(usualAt); got.Value != nil {
		t.Errorf("only six recorded days despite the elapsed week: %+v", got)
	}
}

func TestUsualAgeEmptyAndZero(t *testing.T) {
	lines := board(7, func(int) int { return 1 }, nil)
	if got := UsualFlow(FlowFilter{}, stageStops, lines, nil, 7, usualAt).Age.Current(usualAt); got.Value != nil {
		t.Errorf("count-only record: %+v", got)
	}
	for i := range lines {
		lines[i].Ages = &flowReadAges{Opened: []int64{0}}
		if usualAt.Sub(lines[i].At) < 24*time.Hour {
			lines[i].Ages.Opened[0] = 3600
		}
	}
	if got := UsualFlow(FlowFilter{}, stageStops, lines, nil, 7, usualAt).Age.Current(usualAt); got.Value == nil || *got.Value != 0 {
		t.Errorf("zero age: %+v, want zero without the last day", got)
	}
}

func TestUsualOfOpenedAndMerged(t *testing.T) {
	var merged []FlowEvent
	lines := board(30, func(int) int { return 1 }, nil)
	start := usualAt.AddDate(0, 0, -20)
	for h := start; h.Before(usualAt); h = h.Add(time.Hour) {
		key := "acme/console/issue#" + h.Format("0215")
		for range 2 { // noted twice counts once
			lines = append(lines, FlowLine{At: h, Kind: FlowLineOpened, FlowTags: FlowTags{Repo: "acme/console"}, Key: key + h.Format("01"), Since: h})
		}
		for _, repo := range []string{"acme/console", "acme/console", "acme/docs"} {
			merged = append(merged, FlowEvent{Key: repo + "/pr#1", Repo: repo, At: h})
		}
	}
	all := UsualFlow(FlowFilter{}, nil, lines, merged, 7, usualAt)
	if p, m := all.Produced.At(usualAt), all.Merged.At(usualAt); p.Value == nil || *p.Value != 1 || m.Value == nil || *m.Value != 3 || m.Record != flowMergeRecord {
		t.Errorf("opened %+v, merged %+v", p, m)
	}
	if m := UsualFlow(FlowFilter{Repo: "acme/docs"}, nil, lines, merged, 7, usualAt).Merged.At(usualAt); m.Value == nil || *m.Value != 1 {
		t.Errorf("docs merged %+v", m)
	}
	// Without a record of who wrote it, an author's merges are not known.
	if m := UsualFlow(FlowFilter{Author: FlowAuthorHive}, nil, nil, merged, 7, usualAt).Merged.At(usualAt); m.Value != nil {
		t.Errorf("by author %+v, want not known", m)
	}
}

func TestNoteOpened(t *testing.T) {
	f := OpenFlowRecorder(t.TempDir())
	f.NoteOpened(FlowEvent{Key: "acme/console/issue#1", Repo: "acme/console", At: usualAt.Add(-time.Hour)}, usualAt)
	f.Observe(nil, usualAt)
	lines := recordKinds(f.Lines(usualAt.Add(-time.Minute)), FlowLineOpened)
	if len(lines) != 1 || !lines[0].Since.Equal(usualAt.Add(-time.Hour)) || lines[0].Repo != "acme/console" {
		t.Errorf("lines %+v", lines)
	}
	// It has no author, so it does not say one for the item.
	lines = append(lines, FlowLine{At: usualAt.Add(-2 * time.Hour), Kind: FlowLineRead})
	if v := ViewFlow(FlowFilter{Author: FlowAuthorHive}, nil, lines, []FlowEvent{{Key: "acme/console/issue#1", Repo: "acme/console", At: usualAt.Add(-time.Minute)}}, nil, nil, usualAt); v.Untold != 1 {
		t.Errorf("untold = %d, want 1", v.Untold)
	}
	var none *FlowRecorder
	none.NoteOpened(FlowEvent{Key: "x"}, usualAt)
}
