package autobalance

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The stages Working opens into (hivecommons/hive#28911).

var (
	stageNow   = time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)
	stageStops = []FlowStop{{Label: "Being worked on", Stages: []string{"Claimed", "PR in progress"}}, {Label: "CI", Stages: []string{"CI"}}, {Label: "Review", Stages: []string{"Review"}}}
	stageRules = FlowStageRules{SlowMinItems: 3, OldTimes: 6, OldMin: time.Hour, UsualMinDays: 7}
)

// stay is an item that left a stage ago before now, after minutes there.
func stay(key, stage string, ago time.Duration, minutes int) FlowLine {
	end := stageNow.Add(-ago)
	return FlowLine{At: end, Kind: FlowLineStay, Key: key, Stage: stage, Since: end.Add(-time.Duration(minutes) * time.Minute)}
}

func standing(minutes int) FlowStanding {
	return FlowStanding{Since: stageNow.Add(-time.Duration(minutes) * time.Minute), Known: true}
}

func at(stage string, keys ...string) []FlowItem {
	var out []FlowItem
	for _, k := range keys {
		out = append(out, FlowItem{Key: k, Stage: stage, Working: true})
	}
	return out
}

func usualOf(minutes ...float64) []*FlowTime {
	out := make([]*FlowTime, len(minutes))
	for i, m := range minutes {
		if m > 0 {
			out[i] = &FlowTime{Minutes: m, Samples: 90, WindowHours: 720, Record: flowStageRecord}
		}
	}
	return out
}

func slowStage(v FlowStagesView) string {
	for _, s := range v.Stages {
		if s.Slow {
			return s.Label
		}
	}
	return ""
}

func TestFlowStagesSlow(t *testing.T) {
	ci := []FlowLine{stay("a", "CI", time.Hour, 40), stay("b", "CI", time.Hour, 40), stay("c", "CI", time.Hour, 40)}
	review := []FlowLine{stay("d", "Review", time.Hour, 10), stay("e", "Review", time.Hour, 12), stay("f", "Review", time.Hour, 14)}
	three, two := at("CI", "x", "y", "z"), at("CI", "x", "y")
	busy := append(at("Review", "1", "2", "3", "4"), three...)
	for name, c := range map[string]struct {
		items []FlowItem
		lines []FlowLine
		slow  string
		line  string
	}{
		"the longest median, not the fullest":      {busy, append(ci, review...), "CI", "CI takes the longest: about 40 minutes each, 3 items there now."},
		"two items are too few to be slow":         {append(at("Review", "1", "2", "3"), two...), append(ci, review...), "Review", "Review takes the longest: about 12 minutes each"},
		"two ended stays give no time":             {busy, ci[:2], "", "Review holds the most: 4 items. How long they take is not known yet."},
		"a stay that ended a day ago is no sample": {three, []FlowLine{ci[0], ci[1], stay("c", "CI", 24*time.Hour, 40)}, "", "CI holds the most"},
		"nothing holds three":                      {two, ci, "", ""},
	} {
		v := ViewFlowStages(FlowFilter{}, stageStops, c.items, nil, c.lines, nil, nil, stageRules, stageNow)
		if slowStage(v) != c.slow || !strings.HasPrefix(v.Line, c.line) || (v.Line == "") != (c.line == "") || (v.Line == "") != (v.Source == "") {
			t.Errorf("%s: %q slow, %q from %q", name, slowStage(v), v.Line, v.Source)
		}
	}
	// What stands longer than the median counts, so a stage nothing leaves is
	// not fast.
	since := map[string]FlowStanding{"x": standing(300), "y": standing(300), "z": standing(300), "1": standing(1)}
	if v := ViewFlowStages(FlowFilter{}, stageStops, three, since, ci, nil, nil, stageRules, stageNow); v.Stages[1].Time.Minutes != 170 || v.Stages[1].Time.Samples != 6 {
		t.Errorf("time with what stands there: %+v", v.Stages[1].Time)
	}
}

func TestFlowStagesOld(t *testing.T) {
	items := append(at("CI", "a", "b", "c"), at("Review", "acme/console/pr#7")...)
	held := FlowItem{Key: "held", Stage: "Review"}
	for name, c := range map[string]struct {
		minutes int
		usual   float64
		old     bool
	}{
		"six times the usual is not old": {90, 15, false}, "more is": {91, 15, true},
		"under an hour is not": {59, 2, false}, "an hour is": {60, 2, true}, "no usual, no old": {6000, 0, false},
	} {
		v := ViewFlowStages(FlowFilter{}, stageStops, append(items, held), map[string]FlowStanding{"acme/console/pr#7": standing(c.minutes), "held": standing(90000)}, nil, usualOf(0, 0, c.usual), nil, stageRules, stageNow)
		if v.Stages[2].Old != c.old || strings.Contains(v.Line, "One item in Review has waited") != c.old || v.Stages[2].Oldest.Item != "change 7 of acme/console" || v.Stages[2].Count != 1 {
			t.Errorf("%s: %+v, %q", name, v.Stages[2], v.Line)
		}
		if c.old && (!strings.Contains(v.Source, "It is change 7 of acme/console, one of 1 item in Review") || !strings.Contains(v.Source, "over 30 days")) {
			t.Errorf("%s: source %q", name, v.Source)
		}
	}
}

// Claimed and PR in progress are one stop: an item's time there is one time,
// also while it still stands there, and hold is left out.
func TestFlowStagesJoinedStays(t *testing.T) {
	claimed, wip := stay("a", "Claimed", 30*time.Minute, 20), stay("a", "PR in progress", 10*time.Minute, 20)
	wip.IdleSeconds = 300
	if got := flowStopStays(FlowFilter{}, stageStops, []FlowLine{claimed, wip}); len(got) != 1 || got[0].time != 35*time.Minute {
		t.Errorf("stays = %+v", got)
	}
	since := map[string]FlowStanding{"a": {Since: claimed.At, Idle: 10 * time.Minute, Known: true}}
	v := ViewFlowStages(FlowFilter{}, stageStops, at("PR in progress", "a"), since, []FlowLine{claimed}, nil, nil, stageRules, stageNow)
	if want := stageNow.Add(-40 * time.Minute); !v.Stages[0].Oldest.Since.Equal(want) {
		t.Errorf("since %v, want %v: 20 minutes claimed and 20 of the 30 after it", v.Stages[0].Oldest.Since, want)
	}
}

func TestFlowStagesUsual(t *testing.T) {
	lines := func(days int) []FlowLine {
		out := []FlowLine{{At: stageNow.AddDate(0, 0, -days), Kind: FlowLineRead}}
		for i := range 3 {
			out = append(out, stay("a"+string(rune('0'+i)), "CI", 50*time.Hour, 19))
		}
		return append(out, stay("z", "CI", time.Hour, 600))
	}
	if usual, from := UsualFlowTimes(FlowFilter{}, stageStops, lines(6), stageRules, stageNow); usual[1] != nil || !from.Equal(stageNow.AddDate(0, 0, 1)) {
		t.Errorf("6 days: %+v from %v, want none until tomorrow", usual[1], from)
	}
	if usual, from := UsualFlowTimes(FlowFilter{}, stageStops, lines(7), stageRules, stageNow); usual[1] == nil || usual[1].Minutes != 19 || usual[1].Samples != 3 || !from.IsZero() {
		t.Errorf("7 days: %+v from %v, want 19 minutes without the last day", usual[1], from)
	}
	if usual, from := UsualFlowTimes(FlowFilter{}, stageStops, nil, stageRules, stageNow); usual[1] != nil || !from.Equal(stageNow.AddDate(0, 0, 7)) {
		t.Errorf("no record: %+v from %v", usual[1], from)
	}
}

// A workflow's own columns, a filter, and Buzzsaw's time where it has one.
func TestFlowStagesColumnsFilterAndGiven(t *testing.T) {
	stops := []FlowStop{{Label: "Design", Column: "Design"}, {Label: "CI", Column: "CI"}}
	var items []FlowItem
	for i, repo := range []string{"acme/docs", "acme/docs", "acme/docs", "acme/console"} {
		items = append(items, FlowItem{Key: repo + "/pr#" + string(rune('1'+i)), Stage: "Review", Column: "Design", Working: true, Tags: FlowTags{Repo: repo}})
	}
	given := map[string]FlowTime{"Design": {Minutes: 34, Samples: 212, WindowHours: 168, Record: "Buzzsaw"}}
	v := ViewFlowStages(FlowFilter{Repo: "acme/docs"}, stops, items, nil, nil, nil, given, stageRules, stageNow)
	if v.Stages[0].Count != 3 || v.Line != "Design takes the longest: about 34 minutes each, 3 items there now." || v.Source != "34 minutes in Design, median of 212 stays over 7 days, from Buzzsaw." {
		t.Errorf("%+v", v)
	}
}

// Times are sent, not ages, so a minute later the same board says the same.
func TestFlowStagesAnswerIsSteady(t *testing.T) {
	items, since := at("CI", "a", "b", "c", "d"), map[string]FlowStanding{"a": standing(10), "b": standing(21), "c": standing(33), "d": standing(47)}
	view := func(now time.Time) FlowStagesView {
		return ViewFlowStages(FlowFilter{}, stageStops, items, since, nil, nil, nil, stageRules, now)
	}
	one, two := view(stageNow), view(stageNow.Add(time.Minute))
	if !reflect.DeepEqual(one, two) {
		a, _ := json.Marshal(one)
		b, _ := json.Marshal(two)
		t.Errorf("%s then %s", a, b)
	}
	if got := OpenFlowRecorder("").Standing(); len(got) != 0 {
		t.Errorf("no record: %+v", got)
	}
}

// What came to a stage and left it in the last hour, and how old the items in
// work are.
func TestFlowStagesLastHourAndAge(t *testing.T) {
	reads := []FlowLine{{At: stageNow.Add(-2 * time.Hour), Kind: FlowLineRead}, {At: stageNow.Add(-time.Hour), Kind: FlowLineRead}}
	lines := append(reads, stay("a", "CI", 90*time.Minute, 10), stay("b", "CI", 30*time.Minute, 10), stay("c", "CI", 5*time.Minute, 90), stay("d", "Claimed", 20*time.Minute, 90))
	items := append(at("CI", "x", "y", "z"), at("PR in progress", "d")...)
	items[0].Opened, items[1].Opened, items[2].Opened = stageNow.Add(-72*time.Hour), stageNow.Add(-time.Hour), stageNow.Add(-2*time.Hour)
	items = append(items, FlowItem{Key: "held", Stage: "Review", Opened: stageNow.Add(-9000 * time.Hour)})
	since := map[string]FlowStanding{"x": standing(10), "y": standing(200), "z": {Since: stageNow.Add(-5 * time.Minute)}, "d": standing(20)}
	v := ViewFlowStages(FlowFilter{}, stageStops, items, since, lines, nil, nil, stageRules, stageNow)
	if ci := v.Stages[1]; ci.In == nil || *ci.In != 2 || *ci.Out != 2 {
		t.Errorf("CI in %v out %v, want b and x in, b and c out", ci.In, ci.Out)
	}
	if work := v.Stages[0]; *work.In != 0 || *work.Out != 0 {
		t.Errorf("being worked on in %d out %d: d went on at the same stop", *work.In, *work.Out)
	}
	if v.Age == nil || v.Age.Item != "x" || v.Age.Count != 3 || !v.Age.HalfOpened.Equal(stageNow.Add(-2*time.Hour)) {
		t.Errorf("age %+v, want x, without the held one", v.Age)
	}
	if ci := v.Stages[1]; ci.Age == nil || ci.Age.Count != 3 || ci.StandingCount != 2 || !ci.HalfSince.Equal(stageNow.Add(-105*time.Minute)) || v.Excluded != 1 {
		t.Errorf("CI %+v, want 3 opened, 2 known starts and one item outside Working", ci)
	}
	// A new hour has 15 minutes for its first reading. After that, or with a
	// reading missing before, what moved is not known, and it is not 0.
	for name, c := range map[string]struct {
		lines []FlowLine
		after time.Duration
		known bool
	}{
		"just before the reading is due": {lines, 14 * time.Minute, true}, "when it is overdue": {lines, 15 * time.Minute, false},
		"one reading only": {lines[1:], 0, false}, "a reading missing in between": {append([]FlowLine{reads[0]}, lines[2:]...), 0, false},
	} {
		if v := ViewFlowStages(FlowFilter{}, stageStops, items, since, c.lines, nil, nil, stageRules, stageNow.Add(c.after)); (v.Stages[1].In != nil) != c.known {
			t.Errorf("%s: in %v", name, v.Stages[1].In)
		}
	}
	// Each old item is counted.
	since["x"], since["y"] = standing(500), standing(400)
	if v := ViewFlowStages(FlowFilter{}, stageStops, items, since, nil, usualOf(0, 15, 0), nil, stageRules, stageNow); v.Stages[1].OldItems != 2 {
		t.Errorf("%d old, want 2", v.Stages[1].OldItems)
	}
	// What "Not moving" reports is not said twice, and is still the oldest there.
	items[0].Reported = true
	v = ViewFlowStages(FlowFilter{}, stageStops, items, since, nil, usualOf(0, 15, 0), nil, stageRules, stageNow)
	if ci := v.Stages[1]; ci.OldItems != 1 || ci.Oldest.Item != "x" || ci.oldestOld.Item != "y" {
		t.Errorf("one reported: %+v", ci)
	}
	items[1].Reported = true
	if v = ViewFlowStages(FlowFilter{}, stageStops, items, since, nil, usualOf(0, 15, 0), nil, stageRules, stageNow); v.Stages[1].Old {
		t.Error("both are reported already")
	}
}

// Two readings an hour apart do not show that the hive looked in between.
func TestFlowStagesSilentHour(t *testing.T) {
	f := OpenFlowRecorder(t.TempDir())
	view := func(now time.Time) *int {
		return ViewFlowStages(FlowFilter{}, stageStops, nil, nil, f.Lines(stageNow.Add(-24*time.Hour)), nil, nil, stageRules, now).Stages[1].In
	}
	for m := -90; m <= 5; m += 5 {
		f.Observe(nil, stageNow.Add(time.Duration(m)*time.Minute))
	}
	if view(stageNow.Add(5*time.Minute)) == nil {
		t.Error("looked every five minutes: not known")
	}
	if at := stageNow.Add(5 * time.Minute); f.Silent(at.Add(flowRecordGapMax)) || !f.Silent(at.Add(flowRecordGapMax+time.Second)) {
		t.Error("silent begins after the longest silence a move can be dated in")
	}
	// Blind from 15:05 to 16:01. Both hours have their reading.
	back := stageNow.Add(61 * time.Minute)
	f.Observe(nil, back)
	if in := view(back); in != nil {
		t.Errorf("after a silence: %d came, want not known", *in)
	}
	for m := 66; m <= 125; m += 5 {
		f.Observe(nil, stageNow.Add(time.Duration(m)*time.Minute))
	}
	if view(stageNow.Add(125*time.Minute)) == nil {
		t.Error("an hour after the silence: not known")
	}
	var none *FlowRecorder
	if !none.Silent(stageNow) {
		t.Error("no record sees nothing")
	}
}
