package automerge

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

type fakeNudgeSink struct {
	nudges   []ContributorNudge
	resolved []int
	outcome  ContributorNudgeOutcome
	// presence overrides the default (a registered relay whose online state
	// mirrors outcome.Online) returned by Presence.
	presence *ContributorPresence
	abandons []ContributorAbandon
	revoked  []ContributorAbandon
	// heads / branchUpdates record the ContributorHeadSink calls
	// (hivecommons/hive#20604).
	heads         []ContributorHead
	branchUpdates []string
}

func (f *fakeNudgeSink) ContributorHead(_ context.Context, h ContributorHead) {
	f.heads = append(f.heads, h)
}

func (f *fakeNudgeSink) HiveBranchUpdated(_ context.Context, repo string, number int, fromHead string, _ time.Time) {
	f.branchUpdates = append(f.branchUpdates, fmt.Sprintf("%s#%d@%s", repo, number, fromHead))
}

func (f *fakeNudgeSink) Abandoned(_ context.Context, a ContributorAbandon) {
	f.abandons = append(f.abandons, a)
}

func (f *fakeNudgeSink) AbandonRevoked(_ context.Context, a ContributorAbandon) {
	f.revoked = append(f.revoked, a)
}

func (f *fakeNudgeSink) Presence(_ context.Context, _ string) ContributorPresence {
	if f.presence != nil {
		return *f.presence
	}
	return ContributorPresence{Registered: true, Online: f.outcome.Online}
}

// nudgeOnlySink is a sink without live presence (the pre-presence hub, or
// hivecommons/hive#12561's lazy wrapper before it forwards Presence).
type nudgeOnlySink struct{ inner *fakeNudgeSink }

func (s nudgeOnlySink) Nudge(ctx context.Context, n ContributorNudge) ContributorNudgeOutcome {
	return s.inner.Nudge(ctx, n)
}

func (s nudgeOnlySink) Resolve(ctx context.Context, owner, repo string, number int) {
	s.inner.Resolve(ctx, owner, repo, number)
}

func (f *fakeNudgeSink) Nudge(_ context.Context, n ContributorNudge) ContributorNudgeOutcome {
	f.nudges = append(f.nudges, n)
	return f.outcome
}

func (f *fakeNudgeSink) Resolve(_ context.Context, _, _ string, number int) {
	f.resolved = append(f.resolved, number)
}

func nudgePR(number int, head string, labels ...string) *gh.PullRequest {
	pr := stagePR(number, labels...)
	pr.Head.SHA = gh.Ptr(head)
	pr.User = &gh.User{Login: gh.Ptr("mallory")}
	// mallory's PR was opened by her own hive: the relay trailer makes it
	// author/clanker, the only kind the nudge and adoption apply to.
	pr.Body = gh.Ptr("Fixes the widget.\n\n-- hive: backend=pi model=gpt-6\n")
	pr.Title = gh.Ptr("fix: widget")
	pr.HTMLURL = gh.Ptr("https://github.com/acme/widget/pull/7")
	pr.CreatedAt = &gh.Timestamp{Time: time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)}
	// A contributor's hive posted it (author/clanker): the 072 interrupt
	// machinery applies even when the sink has no presence to consult.
	pr.Body = gh.Ptr("Fixes the widget.\n\n-- hive: mallory-hive\n")
	return pr
}

func newNudgeEngine(t *testing.T, apiURL string, clock *contributorLaneClock, sink ContributorNudgeSink, policy StageLabelPolicy) *Engine {
	t.Helper()
	// Same 404-cache reset as NewClientForTest: the shared "token" and a
	// recycled test-server port would otherwise let an earlier test's 404
	// mask this server (hivecommons/hive#23712).
	hgithub.ResetREST404NegativeCacheForTest()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, apiURL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), clock.now)
	return New(client, Options{
		Now:              clock.now,
		StageLabelPolicy: func() StageLabelPolicy { return policy },
		StageTracker:     NewStageTracker(),
		StageStore:       store,
		ContributorNudge: sink,
	})
}

func seededStageAPI(t *testing.T) (*stageAPI, func()) {
	t.Helper()
	api := &stageAPI{labels: map[string]string{}}
	for _, d := range stagelabels.AllLabelDefs() {
		api.labels[d.Name] = d.Color
	}
	srv := newStageAPI(t, api)
	return api, srv.Close
}

func nudgeComments(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, ContributorNudgeMarkerPrefix) {
			out = append(out, c)
		}
	}
	return out
}

// One nudge comment per PR (hivecommons/hive#17067): posted on entering 072,
// rewritten in place for a new head red for the same reason class and for a
// changed class, rewritten once more as the repeat reminder after
// RenudgeInterval, never a third time for the same class; leaving 072
// resolves the sink entry.
func TestContributorNudgeOncePerPRAndReason(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.statefulComments = true
	clock := &contributorLaneClock{at: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "spawn", Online: true}}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: 72 * time.Hour})
	ctx := context.Background()
	observe := func(pr *gh.PullRequest, reason string) StageLabelResult {
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
		e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
		res, err := e.ApplyStageLabels(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	lastEdit := func() string {
		if len(api.commentEdits) == 0 {
			return ""
		}
		return api.commentEdits[len(api.commentEdits)-1]
	}
	in072 := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
	stalled := append([]string{"stage/stalled"}, in072...)

	res := observe(nudgePR(7, "aaa"), "check-failing:unit")
	if got := nudgeComments(api); len(got) != 1 {
		t.Fatalf("nudges=%d comments=%v", len(got), api.comments)
	} else {
		for _, want := range []string{"reason=check-failing head=aaa n=1 mode=spawn", "@mallory", "`unit`", "push a new head", "parallel fix session"} {
			if !strings.Contains(got[0], want) {
				t.Fatalf("comment missing %q:\n%s", want, got[0])
			}
		}
	}
	if res.Comments != 1 || len(sink.nudges) != 1 || sink.nudges[0].Nudge != 1 || sink.nudges[0].Author != "mallory" ||
		!reflect.DeepEqual(sink.nudges[0].FailingChecks, []string{"unit"}) || sink.nudges[0].HumanChangesRequested {
		t.Fatalf("res=%+v sink=%+v", res, sink.nudges)
	}

	// Same head, same class, next cycles: idempotent, even past the stall
	// threshold (24h) — the repeat window is 72h.
	api.reset()
	clock.advance(time.Hour)
	observe(nudgePR(7, "aaa", in072...), "check-failing:unit")
	if api.writes() != 0 || len(api.commentEdits) != 0 || len(sink.nudges) != 1 {
		t.Fatalf("re-nudged early: comments=%v edits=%v sink=%d", api.comments, api.commentEdits, len(sink.nudges))
	}
	clock.advance(23 * time.Hour)
	observe(nudgePR(7, "aaa", in072...), "check-failing:unit")
	if len(nudgeComments(api)) != 0 || len(api.commentEdits) != 0 || len(sink.nudges) != 1 {
		t.Fatalf("stall threshold nudged: comments=%v edits=%v", api.comments, api.commentEdits)
	}
	if !reflect.DeepEqual(api.added, [][]string{{"stage/stalled"}}) {
		t.Fatalf("stalled label: %v", api.added)
	}

	// New head, still red for the same class (another check): the one
	// comment is rewritten, nothing new is posted, the relay is told, and
	// the class count does not move.
	api.reset()
	clock.advance(time.Hour)
	res = observe(nudgePR(7, "bbb", stalled...), "check-failing:lint")
	if res.Comments != 0 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != 1 {
		t.Fatalf("new head same class: res=%+v comments=%v edits=%v", res, api.comments, api.commentEdits)
	}
	for _, want := range []string{"reason=check-failing head=bbb n=1 mode=spawn", "`lint`"} {
		if !strings.Contains(lastEdit(), want) {
			t.Fatalf("rewrite missing %q:\n%s", want, lastEdit())
		}
	}
	if len(sink.nudges) != 2 || sink.nudges[1].Nudge != 1 || sink.nudges[1].Stalled {
		t.Fatalf("sink=%+v", sink.nudges)
	}
	rec, _ := e.stageStore.Get(stageKey("acme", "widget", 7))
	if rec.NudgeReason != "check-failing" || rec.NudgeReasonCount != 1 || rec.NudgeHead != "bbb" {
		t.Fatalf("ledger %+v", rec)
	}

	// 72h after the class was first counted: the one repeat reminder, as a
	// rewrite; then never again for this class.
	api.reset()
	clock.advance(48 * time.Hour)
	observe(nudgePR(7, "bbb", stalled...), "check-failing:lint")
	if len(nudgeComments(api)) != 0 || len(api.commentEdits) != 2 || !strings.Contains(lastEdit(), "reason=check-failing head=bbb n=2") || !strings.Contains(lastEdit(), "last automatic reminder") {
		t.Fatalf("repeat nudge: comments=%v edits=%v", api.comments, api.commentEdits)
	}
	if len(sink.nudges) != 3 || !sink.nudges[2].Stalled || sink.nudges[2].Nudge != 2 {
		t.Fatalf("sink=%+v", sink.nudges)
	}
	api.reset()
	clock.advance(96 * time.Hour)
	observe(nudgePR(7, "bbb", stalled...), "check-failing:lint")
	if len(nudgeComments(api)) != 0 || len(api.commentEdits) != 2 || len(sink.nudges) != 3 {
		t.Fatalf("third nudge: comments=%v edits=%v sink=%d", api.comments, api.commentEdits, len(sink.nudges))
	}

	// A different class on a new head restarts the count — still as a
	// rewrite of the same comment.
	api.reset()
	res = observe(nudgePR(7, "ccc", stalled...), "changes-requested")
	if res.Comments != 0 || len(nudgeComments(api)) != 0 || len(api.commentEdits) != 3 {
		t.Fatalf("changed reason: res=%+v comments=%v edits=%v", res, api.comments, api.commentEdits)
	}
	for _, want := range []string{"reason=changes-requested head=ccc n=1", "reviewer requested changes"} {
		if !strings.Contains(lastEdit(), want) {
			t.Fatalf("rewrite missing %q:\n%s", want, lastEdit())
		}
	}
	if len(sink.nudges) != 4 || !sink.nudges[3].HumanChangesRequested || sink.nudges[3].Nudge != 1 {
		t.Fatalf("sink=%+v", sink.nudges)
	}
	if len(sink.resolved) != 0 {
		t.Fatalf("resolved while still in 072: %v", sink.resolved)
	}
	if len(api.comments) != 0 {
		t.Fatalf("a second nudge comment was posted: %v", api.comments)
	}

	// New head goes green and awaits review: leaves 072 → Resolve once.
	api.reset()
	observe(nudgePR(7, "ddd", in072...), "required-check-missing:unit")
	if !reflect.DeepEqual(sink.resolved, []int{7}) {
		t.Fatalf("resolved=%v", sink.resolved)
	}
	observe(nudgePR(7, "ddd", "stage/050-review-pending", "role/contributor", "author/clanker"), "required-check-missing:unit")
	if !reflect.DeepEqual(sink.resolved, []int{7}) {
		t.Fatalf("resolve repeated: %v", sink.resolved)
	}
}

// Merged/closed while in 072 resolves the sink; a disabled nudge policy
// posts nothing and never calls the sink; a nil sink still comments.
func TestContributorNudgeTerminalDisabledAndNilSink(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)}
	ctx := context.Background()

	sink := &fakeNudgeSink{outcome: ContributorNudgeOutcome{Mode: "queued", QueueDepth: 3}}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true, ContributorNudge: true})
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(7, "aaa"), "conflicting", false, nil)
	if _, err := e.ApplyStageLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nudgeComments(api); len(got) != 1 || !strings.Contains(got[0], "mode=queued") || !strings.Contains(got[0], "(3 waiting)") || !strings.Contains(got[0], "needs a rebase") {
		t.Fatalf("queued nudge: %v", api.comments)
	}
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(7, "aaa"), "closed", false, nil)
	if _, err := e.ApplyStageLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sink.resolved, []int{7}) {
		t.Fatalf("terminal resolve: %v", sink.resolved)
	}

	api.reset()
	sink = &fakeNudgeSink{}
	e = newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", nudgePR(8, "aaa"), "check-failing:unit", false, nil)
	if _, err := e.ApplyStageLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if len(nudgeComments(api)) != 0 || len(sink.nudges) != 0 {
		t.Fatalf("disabled nudge wrote: %v %v", api.comments, sink.nudges)
	}

	api.reset()
	api.statefulComments = true
	e = newNudgeEngine(t, apiURLOf(t, api), clock, nil, StageLabelPolicy{Enabled: true, ContributorNudge: true, RenudgeInterval: time.Hour})
	pr := nudgePR(9, "aaa")
	e.recordStage(stageLaneTrusted, "acme/widget", "acme", "widget", pr, "status-failure", false, nil)
	if _, err := e.ApplyStageLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if got := nudgeComments(api); len(got) != 1 || !strings.Contains(got[0], "mode=comment") || !strings.Contains(got[0], "`status-failure`") {
		t.Fatalf("nil-sink nudge: %v", api.comments)
	}
	// RenudgeInterval times the repeat: rewritten (not re-posted) after 1h.
	api.reset()
	clock.advance(time.Hour)
	e.recordStage(stageLaneTrusted, "acme/widget", "acme", "widget", nudgePR(9, "aaa", "stage/072-returned-to-contributor", "role/trusted", "author/clanker"), "status-failure", false, nil)
	if _, err := e.ApplyStageLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if len(nudgeComments(api)) != 0 || len(api.commentEdits) != 1 || !strings.Contains(api.commentEdits[0], "reason=check-failing head=aaa n=2") {
		t.Fatalf("renudge interval: comments=%v edits=%v", api.comments, api.commentEdits)
	}
	// A hive-authored PR (self lane → 070-fixing) is never nudged.
	api.reset()
	e.recordStage(stageLaneSelf, "acme/widget", "acme", "widget", nudgePR(10, "aaa"), "check-failing:unit", false, nil)
	if _, err := e.ApplyStageLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if len(nudgeComments(api)) != 0 {
		t.Fatalf("self-lane nudged: %v", api.comments)
	}
}

func TestNudgeDiagnosisAndDue(t *testing.T) {
	checks, asks, human := nudgeDiagnosis("required-check-failing:lint", stageDetail{})
	if !reflect.DeepEqual(checks, []string{"lint"}) || asks != nil || human {
		t.Fatalf("%v %v %v", checks, asks, human)
	}
	_, asks, _ = nudgeDiagnosis(contributorLaneReasonChangesRequested, stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Verdict: "changes_requested"}})
	if len(asks) != 1 {
		t.Fatalf("swarm ask duplicated: %v", asks)
	}
	_, asks, _ = nudgeDiagnosis("label:needs-rebase", stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Verdict: "reject"}})
	if len(asks) != 2 {
		t.Fatalf("asks=%v", asks)
	}
	_, asks, _ = nudgeDiagnosis("something-else", stageDetail{})
	if !reflect.DeepEqual(asks, []string{"something-else"}) {
		t.Fatalf("asks=%v", asks)
	}
	checks, asks, _ = nudgeDiagnosis("optional-check-failing:links", stageDetail{RedChecks: []string{"Playwright", "links"}})
	if !reflect.DeepEqual(checks, []string{"Playwright", "links"}) || asks != nil {
		t.Fatalf("red optional: %v %v", checks, asks)
	}
	checks, _, _ = nudgeDiagnosis("optional-check-failing:links", stageDetail{})
	if !reflect.DeepEqual(checks, []string{"links"}) {
		t.Fatalf("red optional without detail: %v", checks)
	}
}

func TestNudgeDue(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	counted := stagelabels.Record{NudgeHead: "a", NudgeReason: "check-failing", NudgeReasonCount: 1, NudgeReasonAt: now.Add(-73 * time.Hour)}
	cases := []struct {
		name    string
		rec     stagelabels.Record
		head    string
		reason  string
		repeat  time.Duration
		ordinal int
		ok      bool
	}{
		{name: "empty head", rec: stagelabels.Record{}, head: "", reason: "check-failing:unit", repeat: time.Hour},
		{name: "first nudge", rec: stagelabels.Record{}, head: "a", reason: "check-failing:unit", repeat: time.Hour, ordinal: 1, ok: true},
		{name: "same head same class inside window", rec: counted, head: "a", reason: "check-failing:lint", repeat: 100 * time.Hour},
		{name: "same head same class after window", rec: counted, head: "a", reason: "check-failing:lint", repeat: 72 * time.Hour, ordinal: 2, ok: true},
		{name: "zero repeat never re-nudges", rec: counted, head: "a", reason: "check-failing:unit", repeat: 0},
		{name: "zero NudgeReasonAt never re-nudges", rec: stagelabels.Record{NudgeHead: "a", NudgeReason: "check-failing", NudgeReasonCount: 1}, head: "a", reason: "check-failing:unit", repeat: time.Hour},
		{name: "cap reached", rec: stagelabels.Record{NudgeHead: "a", NudgeReason: "check-failing", NudgeReasonCount: 2, NudgeReasonAt: now.Add(-200 * time.Hour)}, head: "a", reason: "check-failing:unit", repeat: time.Hour},
		{name: "new head same class rewrites uncounted", rec: counted, head: "b", reason: "required-check-failing:lint", repeat: time.Hour, ordinal: 0, ok: true},
		{name: "new head same class at cap still rewrites", rec: stagelabels.Record{NudgeHead: "a", NudgeReason: "check-failing", NudgeReasonCount: 2, NudgeReasonAt: now}, head: "b", reason: "check-failing:unit", repeat: time.Hour, ordinal: 0, ok: true},
		{name: "changed class restarts", rec: counted, head: "a", reason: "conflicting", repeat: time.Hour, ordinal: 1, ok: true},
		{name: "legacy record without class", rec: stagelabels.Record{NudgeHead: "a", NudgeCount: 2, LastNudgeAt: now}, head: "a", reason: "check-failing:unit", repeat: time.Hour, ordinal: 1, ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, ok := nudgeDue(tc.rec, tc.head, tc.reason, tc.repeat, now)
			if n != tc.ordinal || ok != tc.ok {
				t.Fatalf("nudgeDue = (%d, %v), want (%d, %v)", n, ok, tc.ordinal, tc.ok)
			}
		})
	}
}

// apiURLOf returns the httptest URL backing api (recorded by newStageAPI).
func apiURLOf(t *testing.T, api *stageAPI) string {
	t.Helper()
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.url == "" {
		t.Fatal("stageAPI has no server URL")
	}
	return api.url
}

func trustedHuman071PR(number int, head string, labels ...string) *gh.PullRequest {
	pr := stagePR(number, append([]string{"role/trusted"}, labels...)...)
	pr.Head.SHA = gh.Ptr(head)
	pr.User = &gh.User{Login: gh.Ptr("clubanderson")}
	return pr
}

func humanNoteComments(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, TrustedHuman071MarkerPrefix) {
			out = append(out, c)
		}
	}
	return out
}

// A trusted human PR entering 071 gets one note per head with the reason, with
// ContributorNudge off; a new head re-arms it.
func TestTrustedHuman071NoteOncePerHeadAndReArms(t *testing.T) {
	api := &stageAPI{labels: map[string]string{}}
	srv := newStageAPI(t, api)
	defer srv.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)}
	e, _, _ := newStageEngine(t, srv.URL, clock)
	sweep := func(head string) {
		t.Helper()
		e.recordStage(stageLaneTrusted, "acme/widget", "acme", "widget", trustedHuman071PR(41, head), "conflicting", false, nil)
		e.noteStageRole("acme", "widget", 41, stagelabels.RoleTrusted)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sweep("aaa")
	notes := humanNoteComments(api)
	if len(notes) != 1 {
		t.Fatalf("want one note, got %q", api.comments)
	}
	for _, want := range []string{TrustedHuman071MarkerPrefix + " head=aaa -->", "@clubanderson", "`stage/071-needs-author`", "conflicts with the base"} {
		if !strings.Contains(notes[0], want) {
			t.Fatalf("note lacks %q:\n%s", want, notes[0])
		}
	}
	clock.at = clock.at.Add(10 * time.Minute)
	sweep("aaa")
	if len(humanNoteComments(api)) != 1 {
		t.Fatalf("same head re-commented: %q", api.comments)
	}
	sweep("bbb")
	notes = humanNoteComments(api)
	if len(notes) != 2 || !strings.Contains(notes[1], "head=bbb -->") {
		t.Fatalf("new head did not re-arm: %q", api.comments)
	}
}

func TestTrustedHuman071NoteNotForClankerOrUntrusted(t *testing.T) {
	api := &stageAPI{labels: map[string]string{}}
	srv := newStageAPI(t, api)
	defer srv.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)}
	e, _, _ := newStageEngine(t, srv.URL, clock)

	clanker := nudgePR(42, "ccc", "role/trusted")
	e.recordStage(stageLaneTrusted, "acme/widget", "acme", "widget", clanker, "conflicting", false, nil)
	e.noteStageRole("acme", "widget", 42, stagelabels.RoleTrusted)

	outsider := stagePR(43)
	outsider.User = &gh.User{Login: gh.Ptr("mallory")}
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", outsider, "conflicting", false, nil)
	e.noteStageRole("acme", "widget", 43, stagelabels.RoleUntrusted)

	if _, err := e.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := humanNoteComments(api); len(got) != 0 {
		t.Fatalf("note posted for clanker/untrusted: %q", got)
	}
}

func TestTrustedHuman071CommentReasons(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		detail stageDetail
		want   string
	}{
		{"conflict", "conflicting", stageDetail{}, "conflicts with the base"},
		{"failing check", "check-failing:unit", stageDetail{}, "- `unit`"},
		{"sign-off", stagelabels.LaneReasonDCOMissing, stageDetail{DCOTotal: 2, DCOUnsigned: 1}, "`Signed-off-by`"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checks, asks, _ := nudgeDiagnosisRouted(tc.reason, tc.detail, nil)
			body := TrustedHuman071Comment(ContributorNudge{Author: "clubanderson", HeadSHA: "abc", FailingChecks: checks, ReviewAsks: asks}, stagelabels.NeedsAuthor)
			if !strings.HasPrefix(body, TrustedHuman071MarkerPrefix+" head=abc -->") || !strings.Contains(body, tc.want) {
				t.Fatalf("body lacks %q:\n%s", tc.want, body)
			}
		})
	}
}

// hivecommons/hive#14668: a fix-pr task the relay failed right after
// dispatch is not reported as received; the comment says the relay could not
// take it, names the relay's reason and promises the retry.
func TestContributorNudgeCommentRelayFailed(t *testing.T) {
	n := ContributorNudge{Author: "alice", HeadSHA: "abc", Nudge: 1}
	body := ContributorNudgeComment(n, ContributorNudgeOutcome{Mode: "queued", Online: true, RelayFailed: true, RelayError: "codex: session busy"})
	if !strings.Contains(body, "could not take this as a `fix-pr` task (codex: session busy)") || !strings.Contains(body, "retry") {
		t.Fatalf("relay-failed comment = %q", body)
	}
	if strings.Contains(body, "received this as a `fix-pr` task") || strings.Contains(body, "Queued in your relay fix queue") {
		t.Fatalf("relay-failed comment must not claim delivery or plain queueing: %q", body)
	}
	if body := ContributorNudgeComment(n, ContributorNudgeOutcome{Mode: "queued", QueueDepth: 2}); !strings.Contains(body, "Queued in your relay fix queue (2 waiting)") {
		t.Fatalf("plain queued comment = %q", body)
	}
}

// hivecommons/hive#24966: a PR the author's relay is push-held from is queued
// for other relays, so the comment must not promise the author's queue.
func TestContributorNudgeCommentPRPushHeld(t *testing.T) {
	n := ContributorNudge{Author: "alice", HeadSHA: "abc", Nudge: 1}
	body := ContributorNudgeComment(n, ContributorNudgeOutcome{Mode: "queued", Online: true, QueueDepth: 1, PRPushHeld: true})
	if !strings.Contains(body, "offered to other contributors' relays") {
		t.Fatalf("PR-held comment = %q", body)
	}
	if strings.Contains(body, "Queued in your relay fix queue") {
		t.Fatalf("PR-held comment must not promise the author's queue: %q", body)
	}
}

// The closing-link reasons (hivecommons/hive#15025) name the number and the
// fix, and only the contradiction — a body-only problem — says a body edit
// releases the PR.
func TestContributorNudgeClosingLinkReasons(t *testing.T) {
	for _, tc := range []struct {
		reason   string
		ask      []string
		notAsk   []string
		sentence string
	}{
		{
			reason: "closing-contradiction:#1023",
			ask:    []string{"The body says #1023 stays open", "also `Closes #1023`", "`same change as #1023`", "No new commit is needed."},
			// The advice must stay keyword-free (review of #29137):
			// "close issue #N" still matches the claim parser's bounded
			// prose gap, so a contributor following it would arm the very
			// close the ask exists to prevent.
			notAsk:   []string{"close issue #1023"},
			sentence: "The hive will not merge it until the PR body is fixed.",
		},
		{
			reason:   "closing-keyword-targets-pr:#1036",
			ask:      []string{"`fix #1036`", "closes pull request #1036 on merge", "`same change as #1036`"},
			sentence: "The hive will not merge it until the head changes.",
		},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			checks, asks, human := nudgeDiagnosis(tc.reason, stageDetail{})
			if len(checks) != 0 || human || len(asks) != 1 {
				t.Fatalf("nudgeDiagnosis(%q) = checks %v asks %v human %v, want one ask", tc.reason, checks, asks, human)
			}
			for _, w := range tc.ask {
				if !strings.Contains(asks[0], w) {
					t.Fatalf("ask %q does not contain %q", asks[0], w)
				}
			}
			for _, w := range tc.notAsk {
				if strings.Contains(asks[0], w) {
					t.Fatalf("ask %q contains %q", asks[0], w)
				}
			}
			body := ContributorNudgeComment(ContributorNudge{Author: "alice", HeadSHA: "abc1234", Nudge: 1, Reason: tc.reason, ReviewAsks: asks}, ContributorNudgeOutcome{})
			if !strings.Contains(body, tc.sentence) || !strings.Contains(body, asks[0]) {
				t.Fatalf("nudge comment = %q, want %q and the ask", body, tc.sentence)
			}
		})
	}
}

func TestTrustedHuman071NoteNeutralisesCopiedMentions(t *testing.T) {
	n := ContributorNudge{Author: "alice", HeadSHA: "abc",
		FailingChecks: []string{"lint @bob"},
		ReviewAsks:    []string{"@carol asked for a test"}}
	got := TrustedHuman071Note(n, stagelabels.NeedsAuthor, true)
	if !strings.Contains(got, "@alice this PR is held") {
		t.Fatalf("deliberate author mention lost: %s", got)
	}
	for _, live := range []string{"@bob", "@carol"} {
		if strings.Contains(got, live) {
			t.Fatalf("copied mention %s survived: %s", live, got)
		}
	}
	if !strings.Contains(got, "`carol`") || !strings.Contains(got, "lint bob") {
		t.Fatalf("copied logins not kept readably: %s", got)
	}
}

// TestNudgeDiagnosisHumanAsksTellContributorToPush pins
// hivecommons/hive#23069: the contributor nudge goes only to contributor PRs,
// which the hive never pushes to, so a maintainer's changes request or
// decision answer must tell the author to push, never that the hive will.
func TestNudgeDiagnosisHumanAsksTellContributorToPush(t *testing.T) {
	for _, reason := range []string{autoMergeReasonHumanChangesRequested, stageReasonDecisionAnswered} {
		t.Run(reason, func(t *testing.T) {
			checks, asks, human := nudgeDiagnosis(reason, stageDetail{})
			if len(checks) != 0 || !human || len(asks) != 1 {
				t.Fatalf("nudgeDiagnosis(%q) = checks %v asks %v human %v, want one human ask", reason, checks, asks, human)
			}
			if strings.Contains(asks[0], "the hive is pushing") || !strings.Contains(asks[0], "push") {
				t.Fatalf("ask %q must tell the contributor to push, not promise a hive push", asks[0])
			}
			n := ContributorNudge{Author: "alice", HeadSHA: "abc1234", Nudge: 1, Reason: reason, ReviewAsks: asks}
			body := ContributorNudgeComment(n, ContributorNudgeOutcome{})
			if !strings.Contains(body, asks[0]) || strings.Contains(body, "the hive is pushing") {
				t.Fatalf("nudge comment = %q, want the ask and no hive-push promise", body)
			}
		})
	}
}

// A PR whose running fix task the sink kept because a check started again
// on the same head — the trailing 072 → 050 hop carries a reason that waits
// on a check — is reported again once it stops waiting on that check: it
// leaves 050 for anywhere but a return to 072 (071 included: the check
// finished and the author owes work), or it stays at 050 for a reason that
// no longer waits on a check (a green head waiting only on review reads
// review-gate:…, and a same-stage reason change appends no hop; a confirmed
// ci-reporting-stalled check has stopped without a verdict), or the check
// it waits on runs on a newer head. A check whose reporting could not be
// read (ci-reporting-unverified) still waits, so it is not reported. The
// checks finished, so the
// task ends and its push key is revoked instead of waiting out the
// worker's lease, which let a worker push a new head over a green or
// reviewed one (review of hivecommons/hive#27141).
func TestResolveNudgeReportsReviewPendingLeftAfterPendingCheck(t *testing.T) {
	reviewPending := func(from stagelabels.Stage, reason string) stagelabels.Record {
		return stagelabels.Record{
			Stage: stagelabels.ReviewPending,
			History: []stagelabels.Hop{
				{From: from, Stage: stagelabels.ReviewPending, Reason: reason, Head: "abc"},
			},
		}
	}
	at := func(reason, head string) stageObservation {
		return stageObservation{Owner: "acme", Repo: "widget", Number: 7, Reason: reason, HeadSHA: head}
	}
	for _, tc := range []struct {
		name string
		rec  stagelabels.Record
		had  bool
		next stagelabels.Stage
		obs  stageObservation
		want bool
	}{
		{"left 072 for a pending check", stagelabels.Record{Stage: stagelabels.ReturnedToContributor}, true, stagelabels.ReviewPending, at("", ""), true},
		{"left 072 for reviewed", stagelabels.Record{Stage: stagelabels.ReturnedToContributor}, true, stagelabels.Reviewed, at("", ""), true},
		{"pending check then reviewed", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.Reviewed, at("", ""), true},
		{"pending check then needs-author", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.NeedsAuthor, at("", ""), true},
		{"required check pending then merge admission", reviewPending(stagelabels.ReturnedToContributor, "required-check-pending:build"), true, stagelabels.AwaitingMergeAdmission, at("", ""), true},
		{"status pending then closed", reviewPending(stagelabels.ReturnedToContributor, "status-pending"), true, stagelabels.None, at("", ""), true},
		{"still waiting on the check", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at("check-pending", "abc"), false},
		{"another check still pending", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at("required-check-pending:build", "abc"), false},
		{"unverified read of the pending check", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at(`ci-reporting-unverified:check="build" head-read: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required`, "abc"), false},
		{"confirmed stall of the pending check", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at(`ci-reporting-stalled:check="build" check-id=42 run=9 attempt=1 job=7 check-state=in_progress job-state=completed job-result="" workflow="build.yml" owner-action-required`, "abc"), true},
		{"left 072 for an unverified check read", reviewPending(stagelabels.ReturnedToContributor, `ci-reporting-unverified:check="build" head-read: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required`), true, stagelabels.Reviewed, at("", ""), true},
		{"left 072 for a confirmed stall", reviewPending(stagelabels.ReturnedToContributor, `ci-reporting-stalled:check="build" check-id=42 run=9 attempt=1 job=7 check-state=in_progress job-state=completed job-result="" workflow="build.yml" owner-action-required`), true, stagelabels.Reviewed, at("", ""), false},
		{"pending check, head unknown", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at("check-pending", ""), false},
		{"pending check then waiting only on review", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at("review-gate:awaiting-review-approval", "abc"), true},
		{"pending check on a newer head", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReviewPending, at("check-pending", "def"), true},
		{"the check ended red again", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.ReturnedToContributor, at("", ""), false},
		{"review pending not entered from 072", reviewPending(stagelabels.AwaitingMergeAdmission, "check-pending"), true, stagelabels.Reviewed, at("", ""), false},
		{"review pending for a review gate", reviewPending(stagelabels.ReturnedToContributor, "review-gate:awaiting-review-approval"), true, stagelabels.Reviewed, at("", ""), false},
		{"no previous record", reviewPending(stagelabels.ReturnedToContributor, "check-pending"), false, stagelabels.Reviewed, at("", ""), false},
	} {
		sink := &fakeNudgeSink{}
		e := &Engine{contributorNudge: sink}
		e.resolveNudge(context.Background(), tc.rec, tc.had, tc.next, tc.obs)
		if got := len(sink.resolved) == 1; got != tc.want {
			t.Errorf("%s: reported = %v, want %v (resolved %v)", tc.name, got, tc.want, sink.resolved)
		}
	}
	// No sink configured: nothing to report, nothing to panic on.
	(&Engine{}).resolveNudge(context.Background(), reviewPending(stagelabels.ReturnedToContributor, "check-pending"), true, stagelabels.Reviewed, stageObservation{})
}

// A PR the reviewers approved while its other checks still ran sits at
// Reviewed with a check-waiting reason — the state the sink keeps a
// failed-check fix task at (fixRunsForFailedCheck). resolveNudge must report
// it on every pass, or the keep could never end: nothing else calls Resolve
// from 060, and the task would ride out the worker's lease and push over a
// head the reviewers already approved (review of hivecommons/hive#27794).
// rec is the record the pass started from, so the pass that ends the wait
// still reads the reason that earned the keep.
func TestResolveNudgeReportsReviewedWhileItsCheckStillRuns(t *testing.T) {
	reviewed := func(reason string) stagelabels.Record {
		return stagelabels.Record{Stage: stagelabels.Reviewed, Reason: reason}
	}
	at := func(reason, head string) stageObservation {
		return stageObservation{Owner: "acme", Repo: "widget", Number: 7, Reason: reason, HeadSHA: head}
	}
	for _, tc := range []struct {
		name string
		rec  stagelabels.Record
		had  bool
		next stagelabels.Stage
		obs  stageObservation
		want bool
	}{
		{"still waiting on the check", reviewed("check-pending"), true, stagelabels.Reviewed, at("check-pending", "abc"), true},
		{"another check still pending", reviewed("check-pending"), true, stagelabels.Reviewed, at("required-check-pending:build", "abc"), true},
		{"unverified read of the check", reviewed("check-pending"), true, stagelabels.Reviewed, at(`ci-reporting-unverified:check="build" head-read: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required`, "abc"), true},
		{"the checks finished", reviewed("check-pending"), true, stagelabels.Reviewed, at("contributor-lane:soaking", "abc"), true},
		{"the author pushed a newer head", reviewed("check-pending"), true, stagelabels.ReviewPending, at("check-pending", "def"), true},
		{"left the ladder merged", reviewed("check-pending"), true, stagelabels.None, at("", ""), true},
		{"back to 072", reviewed("check-pending"), true, stagelabels.ReturnedToContributor, at("", ""), false},
		{"not waiting on a check", reviewed("contributor-lane:soaking"), true, stagelabels.Reviewed, at("contributor-lane:soaking", "abc"), false},
		{"a confirmed stall is not a wait", reviewed(`ci-reporting-stalled:check="build" check-id=42 run=9 attempt=1 job=7 check-state=in_progress job-state=completed job-result="" workflow="build.yml" owner-action-required`), true, stagelabels.Reviewed, at("", ""), false},
		{"no previous record", reviewed("check-pending"), false, stagelabels.Reviewed, at("check-pending", "abc"), false},
	} {
		sink := &fakeNudgeSink{}
		e := &Engine{contributorNudge: sink}
		e.resolveNudge(context.Background(), tc.rec, tc.had, tc.next, tc.obs)
		if got := len(sink.resolved) == 1; got != tc.want {
			t.Errorf("%s: reported = %v, want %v (resolved %v)", tc.name, got, tc.want, sink.resolved)
		}
	}
	// No sink configured: nothing to report, nothing to panic on.
	(&Engine{}).resolveNudge(context.Background(), reviewed("check-pending"), true, stagelabels.Reviewed, stageObservation{})
}

// An approval withdrawn while the check still runs drops the PR from 060 back
// to 050, where the sink keeps the failed-check task. The later passes start
// from a 050 record whose last hop came from 060, so they must report too, up
// to the one that sees the wait end, or the task rides out the worker's lease
// over a green head (review of hivecommons/hive#27830).
func TestResolveNudgeReportsAfterTheApprovalIsWithdrawn(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	store.ObserveHead(key, "aaa", stagelabels.ReviewPending, "check-pending")
	store.ObserveHead(key, "aaa", stagelabels.Reviewed, "check-pending")
	for i, tc := range []struct {
		reason   string
		reported int
	}{
		{"check-pending", 1},                        // the move 060 → 050
		{"check-pending", 2},                        // still waiting at 050
		{"review-gate:awaiting-review-approval", 3}, // the wait ends
		{"review-gate:awaiting-review-approval", 3}, // nothing left to report
	} {
		contributorStagePass(t, e, api, nudgePR(7, "aaa"), tc.reason)
		if rec, _ := store.Get(key); rec.Stage != stagelabels.ReviewPending {
			t.Fatalf("pass %d: record = %s, want 050", i+1, rec.Stage)
		}
		if len(sink.resolved) != tc.reported {
			t.Fatalf("pass %d (%s): reports = %d, want %d", i+1, tc.reason, len(sink.resolved), tc.reported)
		}
	}
}

// The same kept task at 060 ends when a red check sends a person's PR to 071
// (review of hivecommons/hive#27830).
func TestKeptTaskEndsWhenTheReviewedPullRequestMovedToNeedsAuthor(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	store.ObserveHead(key, "aaa", stagelabels.ReviewPending, "check-pending")
	store.ObserveHead(key, "aaa", stagelabels.Reviewed, "check-pending")
	pr := stagePR(7, "author/human")
	pr.Head.SHA = gh.Ptr("aaa")
	pr.User = &gh.User{Login: gh.Ptr("someone")}
	contributorStagePass(t, e, api, pr, "check-failing:unit")
	if rec, _ := store.Get(key); rec.Stage != stagelabels.NeedsAuthor {
		t.Fatalf("record = %s, want 071 for a person's red head", rec.Stage)
	}
	if len(sink.resolved) != 1 || sink.resolved[0] != 7 {
		t.Fatalf("the move from 060 to 071 did not report the leave: resolved=%v", sink.resolved)
	}
}

// contributorStagePass observes acme/widget#7 once through the contributor
// lane and runs the stage pass, the way a sweep does.
func contributorStagePass(t *testing.T, e *Engine, api *stageAPI, pr *gh.PullRequest, reason string) {
	t.Helper()
	api.reset()
	e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
	e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
	if _, err := e.ApplyStageLabels(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The flap dampener (#16974) refuses the fourth 072↔050 move on one head
// inside 30 minutes and leaves the record at 072 — but the pass still
// classified the PR at 050 for a check running again on that head, so the
// leave resolveNudge would report ("the PR left 072") never happened: the
// hub would drop the running fix task and revoke its push key while the
// check merely re-ran, the exact drop hivecommons/hive#27136 stops. The
// refused move is therefore not reported, and the next real move still is
// (review of hivecommons/hive#27141).
func TestSuppressedFlapKeepsTheFixTaskForTheNextRealMove(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	// The label flapped 072↔050 four times on head aaa inside the window,
	// so the dampener refuses the next 072→050 move.
	flapLabelToDampener(t, store, key)
	// The pass meets the dampener: the check started again on the same
	// head, the store refuses the fifth move, and the record stays 072 —
	// so no leave is reported.
	contributorStagePass(t, e, api, nudgePR(7, "aaa"), "check-pending")
	if rec, _ := store.Get(key); rec.Stage != stagelabels.ReturnedToContributor {
		t.Fatalf("record = %s, want the dampener to keep it at 072", rec.Stage)
	}
	if len(sink.resolved) != 0 {
		t.Fatalf("the suppressed flap reported the leave: resolved=%v", sink.resolved)
	}
	// Past the 30-minute window the same move is real again and reports.
	clock.advance(31 * time.Minute)
	contributorStagePass(t, e, api, nudgePR(7, "aaa"), "check-pending")
	if rec, _ := store.Get(key); rec.Stage != stagelabels.ReviewPending {
		t.Fatalf("record = %s, want the real move past the window", rec.Stage)
	}
	if len(sink.resolved) != 1 || sink.resolved[0] != 7 {
		t.Fatalf("the later real move did not report: resolved=%v", sink.resolved)
	}
}

// flapLabelToDampener drives acme/widget#7's record through enough 072↔050
// moves on head aaa inside the window that the store's transition dampener
// refuses the next 072→050 one: moves into 072 are exempt from refusal, so
// all land, and the record ends at 072.
func flapLabelToDampener(t *testing.T, store *stagelabels.Store, key string) {
	t.Helper()
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "check-failing:unit")
	for _, hop := range []struct {
		stage  stagelabels.Stage
		reason string
	}{
		{stagelabels.ReviewPending, "check-pending"},
		{stagelabels.ReturnedToContributor, "check-failing:unit"},
		{stagelabels.ReviewPending, "check-pending"},
		{stagelabels.ReturnedToContributor, "check-failing:unit"},
	} {
		if tr := store.ObserveHead(key, "aaa", hop.stage, hop.reason); tr.Suppressed {
			t.Fatalf("setup: the %s flap was already suppressed", hop.reason)
		}
	}
}

// The dampener gate keeps only a move that still waits on a check: a
// suppressed 072→050 move classified for a confirmed reporting stall is a
// real leave the store only delayed, so it is reported — the check has
// provably stopped, and the task it would have kept ends (review of
// hivecommons/hive#27141).
func TestSuppressedFlapStillReportsAConfirmedStall(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	flapLabelToDampener(t, store, key)
	// The pass meets the dampener on a stalled check: the store refuses the
	// move, but the leave is reported anyway.
	contributorStagePass(t, e, api, nudgePR(7, "aaa"),
		`ci-reporting-stalled:check="build" check-id=42 run=9 attempt=1 job=7 check-state=in_progress job-state=completed job-result="" workflow="build.yml" owner-action-required`)
	if rec, _ := store.Get(key); rec.Stage != stagelabels.ReturnedToContributor {
		t.Fatalf("record = %s, want the dampener to keep it at 072", rec.Stage)
	}
	if len(sink.resolved) != 1 || sink.resolved[0] != 7 {
		t.Fatalf("the suppressed stall was not reported: resolved=%v", sink.resolved)
	}
}

// The dampener gate also holds for a check whose reporting could not be
// read: an unverified re-read says nothing about whether the check
// finished, so a suppressed 072→050 move classified for it is the keep's
// own case and is not reported — reporting it would drop the running fix
// task and revoke its push key mid-check (review of
// hivecommons/hive#27141).
func TestSuppressedFlapKeepsAnUnverifiedReadOfTheCheck(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	flapLabelToDampener(t, store, key)
	contributorStagePass(t, e, api, nudgePR(7, "aaa"),
		`ci-reporting-unverified:check="build" head-read: api-http-502 (permission/rate-limit/unavailable; not a CI verdict) owner-action-required`)
	if rec, _ := store.Get(key); rec.Stage != stagelabels.ReturnedToContributor {
		t.Fatalf("record = %s, want the dampener to keep it at 072", rec.Stage)
	}
	if len(sink.resolved) != 0 {
		t.Fatalf("the suppressed unverified read reported the leave: resolved=%v", sink.resolved)
	}
}

// A kept task whose PR moved on to 071 ends too: the check finished and
// the author owes work, so the queue hears the leave instead of waiting
// out the worker's lease. A move straight from 072 to 071 reports nothing
// — the nudge stays with the author (review of hivecommons/hive#27141).
func TestKeptTaskEndsWhenThePullRequestMovedToNeedsAuthor(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	sink := &fakeNudgeSink{}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	key := stageKey("acme", "widget", 7)
	// 072 for a red check, then 050 for the re-run: the trailing hop is
	// the keep's own move.
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "check-failing:unit")
	store.ObserveHead(key, "aaa", stagelabels.ReviewPending, "check-pending")
	// someone writes by hand, so the red check sends the PR to 071.
	pr := stagePR(7, "author/human")
	pr.Head.SHA = gh.Ptr("aaa")
	pr.User = &gh.User{Login: gh.Ptr("someone")}
	contributorStagePass(t, e, api, pr, "check-failing:unit")
	if rec, _ := store.Get(key); rec.Stage != stagelabels.NeedsAuthor {
		t.Fatalf("record = %s, want 071 for a person's red head", rec.Stage)
	}
	if len(sink.resolved) != 1 || sink.resolved[0] != 7 {
		t.Fatalf("the move to 071 did not report the leave: resolved=%v", sink.resolved)
	}
}

// activityHeadSink records the record's ActivityHead each time the sink
// hears a leave, the way the dashboard hub's keep (fixRunsWhileChecksPending)
// reads it when judging the report.
type activityHeadSink struct {
	*fakeNudgeSink
	store     *stagelabels.Store
	atResolve []string
}

func (s *activityHeadSink) Resolve(ctx context.Context, owner, repo string, number int) {
	if rec, ok := s.store.Get(stageKey(owner, repo, number)); ok {
		s.atResolve = append(s.atResolve, rec.ActivityHead)
	}
	s.fakeNudgeSink.Resolve(ctx, owner, repo, number)
}

// A head move ends a kept task on the pass that sees it: the sink's keep
// reads the record's ActivityHead against the dispatch's head, so the
// leave report must carry the new head already noted. The pass notes its
// activity before it reports — a report that outran the note was re-kept
// for one pass on the stale head, during which the worker could push its
// old-head fix over the author's newer head (review of
// hivecommons/hive#27141).
func TestResolveNudgeReportsAHeadMoveWithTheNotedHead(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	sink := &activityHeadSink{fakeNudgeSink: &fakeNudgeSink{}}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	sink.store = store
	key := stageKey("acme", "widget", 7)
	// 072 for a red check, then 050 for the re-run on the same head: the
	// trailing hop is the keep's own move, and the activity note names the
	// head a live dispatch works on.
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "check-failing:unit")
	store.ObserveHead(key, "aaa", stagelabels.ReviewPending, "check-pending")
	store.NoteActivity(key, stagelabels.Activity{Head: "aaa"})
	// The author pushes a newer head whose own checks are pending: same
	// stage, so no hop is appended, and the leave is reported for the head
	// move alone.
	contributorStagePass(t, e, api, nudgePR(7, "bbb"), "check-pending")
	if len(sink.resolved) != 1 || sink.resolved[0] != 7 {
		t.Fatalf("the head move did not report the leave: resolved=%v", sink.resolved)
	}
	if len(sink.atResolve) != 1 || !strings.EqualFold(sink.atResolve[0], "bbb") {
		t.Fatalf("the report read ActivityHead=%v, want the new head bbb noted before it", sink.atResolve)
	}
}

// The reviewers approve a head while its other checks still run, so the PR
// sits at 060-reviewed for a check-waiting reason — the state the sink kept
// a failed-check fix task at (fixRunsForFailedCheck). Nothing re-ran Resolve
// from there (review of hivecommons/hive#27794): the keep could never end,
// and the task rode out the worker's lease with its push key still lent. The
// pass now reports from Reviewed on every pass while the reason still waits
// on a check, and the report carries the noted head the sink's keep reads,
// so a head move ends the task on the pass that sees it.
func TestResolveNudgeReportsFromReviewedOnEveryPass(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)}
	sink := &activityHeadSink{fakeNudgeSink: &fakeNudgeSink{}}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, sink, StageLabelPolicy{Enabled: true})
	store := e.stageStoreOrShared()
	sink.store = store
	key := stageKey("acme", "widget", 7)
	// 072 for a red check, 050 for the re-run, then the reviewers approved
	// the head while the check still ran: 060 for a check-waiting reason,
	// where a failed-check keep lives.
	store.ObserveHead(key, "aaa", stagelabels.ReturnedToContributor, "check-failing:unit")
	store.ObserveHead(key, "aaa", stagelabels.ReviewPending, "check-pending")
	store.ObserveHead(key, "aaa", stagelabels.Reviewed, "check-pending")
	e.noteStageVerdict("acme", "widget", 7, ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"})
	// The pass keeps the PR at 060 for the still-running check and reports
	// the leave: the sink can end the keep once its wait is over.
	contributorStagePass(t, e, api, nudgePR(7, "aaa"), "check-pending")
	if rec, _ := store.Get(key); rec.Stage != stagelabels.Reviewed {
		t.Fatalf("record = %s, want 060 for an approved head whose check still runs", rec.Stage)
	}
	if len(sink.resolved) != 1 || sink.resolved[0] != 7 {
		t.Fatalf("the pass at 060 did not report the leave: resolved=%v", sink.resolved)
	}
	// The author pushes a newer head whose own checks are pending: same
	// stage, so no hop is appended, and the leave is reported for the head
	// move alone, carrying the new head.
	contributorStagePass(t, e, api, nudgePR(7, "bbb"), "check-pending")
	if len(sink.resolved) != 2 {
		t.Fatalf("the later pass at 060 did not report the leave: resolved=%v", sink.resolved)
	}
	if len(sink.atResolve) != 2 || !strings.EqualFold(sink.atResolve[1], "bbb") {
		t.Fatalf("the report read ActivityHead=%v, want the new head bbb noted before it", sink.atResolve)
	}
}
