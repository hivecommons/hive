package dashboard

import (
	"fmt"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// Whether the open work grows or shrinks (hivecommons/hive#28887).

var queueNow = time.Date(2026, 12, 30, 20, 40, 0, 0, time.UTC)

func queueKeys(from, to int) []string {
	var keys []string
	for i := from; i < to; i++ {
		keys = append(keys, fmt.Sprintf("acme/console/pr#%03d", i))
	}
	return keys
}

func queueSample(h *flowHistory, keys []string, stages map[string]int, at time.Time) {
	open := len(keys)
	h.NoteOpen(keys, at)
	h.Sample(flowMovingSample{Open: &open, Stages: stages}, at)
}

func sum(series []*int) (total, hours int) {
	for _, v := range series {
		if v != nil {
			total, hours = total+*v, hours+1
		}
	}
	return total, hours
}

// What came in minus what left is the change in the open count, also across a
// restart, and the first reading claims nothing about the time before it.
func TestFlowQueueAddsUpAcrossARestart(t *testing.T) {
	path := flowTestPath(t)
	stages := map[string]int{simpleStageCI: 1}
	at := queueNow.Add(-90 * time.Minute)
	h := newFlowHistory(path)
	queueSample(h, queueKeys(0, 100), stages, at)
	if s := h.MovingSince(at); len(s) != 1 || s[0].In != nil || s[0].Out != nil {
		t.Fatalf("first reading = %+v, want no numbers for what came before", s)
	}
	queueSample(h, queueKeys(10, 115), stages, at.Add(15*time.Minute)) // 15 in, 10 out
	h.NoteOpen(queueKeys(10, 118), at.Add(20*time.Minute))             // 3 in, kept until the next sample
	h.RecordOpened([]flowOpenedIssue{flowIssue(1, at)}, at.Add(20*time.Minute))
	h = newFlowHistory(path)                                           // a restart
	queueSample(h, queueKeys(30, 118), stages, at.Add(35*time.Minute)) // 20 out

	q := flowQueue(h.MovingSince(at), 88, queueNow)
	in, _ := sum(q.Arriving)
	out, _ := sum(q.Leaving)
	if in != 18 || out != 30 || 100+in-out != 88 {
		t.Fatalf("in %d, out %d; want 18 and 30, which take 100 to 88", in, out)
	}
}

func TestFlowQueueLeavesGapsAsGaps(t *testing.T) {
	h := newFlowHistory("")
	stages := map[string]int{simpleStageCI: 1}
	queueSample(h, queueKeys(0, 10), stages, queueNow.Add(-5*time.Hour))
	queueSample(h, queueKeys(0, 40), stages, queueNow.Add(-10*time.Minute)) // five silent hours
	q := flowQueue(h.MovingSince(queueNow.Add(-24*time.Hour)), 40, queueNow)
	if _, hours := sum(q.Arriving); hours != 0 {
		t.Errorf("30 items are dated although nobody watched for five hours: %d hours", hours)
	}
	recorded := 0
	for _, hour := range q.Hours {
		if hour.Counts != nil {
			recorded++
		}
	}
	if len(q.Hours) != 24 || recorded != 2 {
		t.Errorf("%d of %d hours recorded, want 2 of 24", recorded, len(q.Hours))
	}
	if q.Change != nil {
		t.Errorf("change = %d from a reading five hours old", *q.Change)
	}
	// An incomplete board has no stages, and what came and went waits.
	h.Sample(flowMovingSample{Moving: 1}, queueNow.Add(10*time.Minute))
	if s := h.MovingSince(queueNow); len(s) != 1 || s[0].In != nil {
		t.Errorf("a sample of an incomplete board = %+v", s)
	}
}

func TestFlowQueueChange(t *testing.T) {
	open := 185
	for ago, want := range map[time.Duration]bool{59 * time.Minute: false, 60 * time.Minute: true, 90 * time.Minute: true, 91 * time.Minute: false} {
		q := flowQueue([]flowMovingSample{{At: queueNow.Add(-ago), Open: &open}}, 197, queueNow)
		if (q.Change != nil) != want || want && *q.Change != 12 {
			t.Errorf("a reading %s old: change = %v, want one: %v", ago, q.Change, want)
		}
	}
}

// The bands count the monitor's rows by the monitor's columns.
func TestFlowStageCounts(t *testing.T) {
	items := []StageTrackerItem{flowRow(1, simpleStageCI, "moving"), flowRow(2, simpleStageCI, "stuck"), flowRow(3, simpleStageReview, "asks"), {Kind: "pr", Repo: "acme/console", Number: 4}}
	got := flowStageCounts(items)
	if got[simpleStageCI] != 2 || got[simpleStageReview] != 1 || len(got) != 2 {
		t.Fatalf("counts = %v", got)
	}
	if len(flowOpenKeys(items)) != 4 {
		t.Error("the open set must hold every item the open count counts")
	}
	q := flowQueue([]flowMovingSample{{At: queueNow, Stages: got}}, 4, queueNow)
	last := q.Hours[len(q.Hours)-1]
	if !last.At.Equal(queueNow.Truncate(time.Hour)) || len(last.Counts) != len(q.Stages) || last.Counts[4] != 2 {
		t.Errorf("this hour = %+v for %v", last, q.Stages)
	}
}

// What the Flow card can be narrowed by is on every item of the long record
// (hivecommons/hive#28911).
func TestFlowRecordItems(t *testing.T) {
	simple := func(stage string) *StageTrackerSimple { return &StageTrackerSimple{Stage: stage} }
	resp := &StageTrackerResponse{
		Workflows: &StageTrackerWorkflows{Repos: map[string]StageTrackerWorkflow{"acme/docs": {Name: "docs", Version: "2"}, "acme/broken": {Name: "x", Version: "1", Error: "missing"}}},
		Items: []StageTrackerItem{
			{Kind: "issue", Repo: "acme/console", Number: 1, Author: "rita", AuthorKind: authorKindHuman, EndUserIssue: true, HealthGroup: askpolicy.GroupMoving, Simple: simple(simpleStageCI)},
			{Kind: "pr", Repo: "acme/console", Number: 2, NestedUnder: 1, Author: "hive[bot]", AuthorKind: authorKindHive, HealthGroup: askpolicy.GroupMoving, Simple: simple(simpleStageCI)},
			{Kind: "pr", Repo: "acme/docs", Number: 3, Author: "ben", AuthorKind: authorKindClanker, HealthGroup: askpolicy.GroupHeld, Simple: simple(simpleStageReview)},
			{Kind: "pr", Repo: "acme/broken", Number: 1, Author: "renovate[bot]", AuthorKind: authorKindHuman, Simple: simple(simpleStageReview)},
		}}
	got := flowRecordItems(resp)
	if len(got) != 4 {
		t.Fatalf("%d items, want every open item", len(got))
	}
	if g := got[0]; !g.Tags.EndUser || g.Tags.Author != autobalance.FlowAuthorContributor || !g.Working || g.Stage != simpleStageCI {
		t.Errorf("an end user's issue: %+v", g)
	}
	if g := got[1]; !g.Tags.EndUser || g.Tags.Author != autobalance.FlowAuthorHive || g.Working || g.Stage != "" {
		t.Errorf("the change drawn on its row: %+v, want it for the end user, with no stage of its own", g)
	}
	if g := got[2]; g.Tags.EndUser || g.Tags.Author != autobalance.FlowAuthorContributor || g.Tags.Workflow != "docs@2" || g.Working {
		t.Errorf("a contributor's worker, on hold: %+v", g)
	}
	if g := got[3]; g.Tags.EndUser || g.Tags.Author != "" || g.Tags.Workflow != got[0].Tags.Workflow || g.Tags.Workflow == "" {
		t.Errorf("another bot, in a repository whose workflow does not load: %+v, want no author and the default workflow", g)
	}
}

func TestFlowRecordAuthor(t *testing.T) {
	for name, c := range map[string]struct {
		it   StageTrackerItem
		want string
	}{
		"a producer under a person's account": {StageTrackerItem{Kind: "issue", Author: "rita", AuthorKind: authorKindHuman, Origin: "quality"}, autobalance.FlowAuthorHive},
		"a person":                            {StageTrackerItem{Kind: "issue", Author: "rita", AuthorKind: authorKindHuman}, autobalance.FlowAuthorContributor},
		"a person, on the dashboard":          {StageTrackerItem{Kind: "issue", Author: "hive[bot]", AuthorKind: authorKindHive, Origin: config.OriginSourceDashboard}, autobalance.FlowAuthorContributor},
		"another bot's issue":                 {StageTrackerItem{Kind: "issue", Author: "renovate[bot]", AuthorKind: authorKindHive}, ""},
		"the hive's change":                   {StageTrackerItem{Kind: "pr", Author: "rita", AuthorKind: authorKindHive}, autobalance.FlowAuthorHive},
		"a contributor's worker":              {StageTrackerItem{Kind: "pr", Author: "ben", AuthorKind: authorKindClanker}, autobalance.FlowAuthorContributor},
		"nobody knows":                        {StageTrackerItem{Kind: "pr", Author: "x"}, ""},
	} {
		if got := flowRecordAuthor(c.it); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
