package conformance

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/hub/marketplace/curated"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
)

const (
	// updateGoldenEnv rewrites the transcripts instead of comparing.
	updateGoldenEnv = "HIVE_UPDATE_GOLDEN"
	// exampleWorkflows are the shipped example workflows, laid out as the
	// store lays them out: <name>/<version>.json.
	exampleWorkflows = "../../../examples/workflows/*/*.json"

	testOwner = "acme"
	testRepo  = "widgets"
	issueNo   = 1
	prNo      = 2

	// The release-candidate script's digests (#28730). They match the
	// sha256:* pattern bluefin-release counts; a pull request the script
	// merges but no candidate holds is prInNoCandidate.
	digestOne       = "sha256:1111"
	digestTwo       = "sha256:2222"
	digestThree     = "sha256:3333"
	digestFour      = "sha256:4444"
	prInNoCandidate = 9

	// transcriptLevel is the ACMM level every transcript's header pins as the
	// level its script ran under. The transition engine takes no level, but
	// the scripts assume L6: their pull request steps feed the engine a merge
	// lane's reason, and merge lanes stage pull requests only at L6; below L5
	// the label writes the transcripts record would not go through either.
	// The header is the record of that assumption. The scenarios at the
	// other levels and for restricted openers (#28679) are pinned beside it:
	// scenarios_test.go runs that table next to the engine, calling the
	// functions that apply the level and the opener, and
	// evaluator_scenarios_test.go runs the rows whose answer is the
	// evaluator's (#28656), which takes the level and the opener as its cap.
	transcriptLevel = "L6"
)

// registered is every workflow this repository ships: the built-in one, the
// curated marketplace models and the examples.
func registered(t *testing.T) map[string]*workflowmodel.Model {
	t.Helper()
	out := map[string]*workflowmodel.Model{}
	add := func(m *workflowmodel.Model) {
		key := m.Metadata.Name + "@" + m.Spec.Meta.Version
		if out[key] != nil {
			t.Fatalf("workflow %s is registered twice", key)
		}
		out[key] = m
	}
	add(hivedefault.Model())
	entries, errs := curated.Load()
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, e := range entries {
		add(e.Model)
	}
	files, err := filepath.Glob(exampleWorkflows)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var m workflowmodel.Model
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if want := filepath.Join(m.Metadata.Name, m.Spec.Meta.Version+".json"); !strings.HasSuffix(f, want) {
			t.Fatalf("%s holds %s@%s", f, m.Metadata.Name, m.Spec.Meta.Version)
		}
		add(&m)
	}
	return out
}

// item is one issue or pull request as the forge holds it between steps: its
// labels carry over, so a step sees what the engine wrote in the last one.
type item struct{ labels []string }

func (it *item) Apply(_ context.Context, _ stageengine.Ref, _ []string, want stagelabels.Desired) (stagelabels.Outcome, error) {
	add, remove := stagelabels.Plan(it.labels, want)
	it.labels = slices.DeleteFunc(it.labels, func(l string) bool { return slices.Contains(remove, l) })
	it.labels = append(it.labels, add...)
	return stagelabels.Outcome{Stage: want.Stage, Added: add, Removed: remove}, nil
}

// step is one thing that happens to an item. Label is what a person puts on
// it first; set changes the facts from here on; lane is what a merge lane
// reports for this step, where the facts alone do not say.
type step struct {
	name  string
	label string
	lane  string
	set   func(f *stageengine.Facts)
}

func checks(s string) func(*stageengine.Facts) {
	return func(f *stageengine.Facts) { f.PR.Checks = stageengine.ParseChecks(s) }
}

func review(s string) func(*stageengine.Facts) {
	return func(f *stageengine.Facts) { f.PR.Review.State = stageengine.ParseReview(s) }
}

// The scripts cover a filed issue to a merged pull request, with the detours
// on the way. The labels are those the shipped workflows' rules read.
var issueScript = []step{
	{name: "opened"},
	{name: "waits for triage", label: "needs-triage", set: func(f *stageengine.Facts) { f.Issue.TriageAwaiting = "carries needs-triage" }},
	{name: "accepted", label: "triage/accepted", set: func(f *stageengine.Facts) { f.Issue.TriageAwaiting = "" }},
	{name: "claimed", set: func(f *stageengine.Facts) {
		f.Issue.Bucket = stageengine.BucketClaimed
		f.Issue.Claim = &stageengine.ClaimFact{Holder: "worker", Kind: "human"}
	}},
	{name: "parked for a person", set: func(f *stageengine.Facts) { f.Park.NeedsHuman = true }},
	{name: "answered", set: func(f *stageengine.Facts) { f.Park.NeedsHuman = false }},
	{name: "covered by a pull request", set: func(f *stageengine.Facts) {
		f.Issue.Claim, f.Issue.Bucket = nil, stageengine.BucketCoveredByPR
		f.Issue.CoveringPR = &stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem}
	}},
	{name: "closed", set: func(f *stageengine.Facts) { f.Open = false }},
}

var prScript = []step{
	{name: "draft opened", label: "Docs analysis", set: func(f *stageengine.Facts) { f.Draft = true }},
	{name: "verified", label: "verified"},
	{name: "ready, checks running", set: func(f *stageengine.Facts) { f.Draft = false; checks("pending")(f) }},
	{name: "checks green, no review", set: checks("green")},
	{name: "changes requested", set: func(f *stageengine.Facts) { review("changes_requested")(f); f.PR.ChangesRequested = true }},
	{name: "fixed and approved", set: func(f *stageengine.Facts) { review("approved")(f); f.PR.ChangesRequested = false }},
	{name: "a check goes red", set: checks("red")},
	{name: "conflicts with its base", set: func(f *stageengine.Facts) { checks("green")(f); f.PR.Conflicting = true }},
	{name: "conflict solved", set: func(f *stageengine.Facts) { f.PR.Conflicting = false }},
	{name: "parked for a person", set: func(f *stageengine.Facts) { f.Park.NeedsHuman = true }},
	{name: "answered", set: func(f *stageengine.Facts) { f.Park.NeedsHuman = false }},
	{name: "past every merge gate", lane: prstage.AutoMergeReasonMergeQueueRequired},
	{name: "merged", set: func(f *stageengine.Facts) { f.Open, f.Merged = false, true }},
}

// based returns a step that retargets the pull request at branch and, when
// origin is set, names the item this one is a backport of (#28729).
func based(branch, origin string) step {
	return step{name: "based on " + branch, set: func(f *stageengine.Facts) {
		f.PR.BaseRef = branch
		f.PR.BackportOf = origin
	}}
}

// streamScript is the stream scenario (hivecommons/hive#28729): the same
// green, approved pull request retargeted at the branches of streams that
// declare different gates and merge methods, a base branch that matches no
// stream, one that matches two, and a backport naming the item it comes
// from. It runs for every shipped workflow; a model that declares no
// streams emits no section, so the transcripts of every workflow shipped
// today are unchanged — pinned by TestShippedWorkflowsDeclareNoStreams.
var streamScript = []step{
	{name: "opened against main", set: func(f *stageengine.Facts) {
		f.Draft = false
		checks("green")(f)
		review("approved")(f)
		f.PR.BaseRef = "main"
	}},
	based("testing", ""),
	based("lts", ""),
	based("scratch", ""),
	based("release/6.x", ""),
	based("release/6.1", "acme/widgets#1"),
}

// play runs script on one new item bound to p and returns a line per step:
// what the engine decided, why, what it wrote, and whom the item goes to.
// suffix, when not nil, appends one more | field to every line; the stream
// scenario uses it to say which stream the item's base branch follows.
func play(t *testing.T, p *workflowmodel.Profile, kind stagelabels.Item, number int, role stagelabels.Role, script []step, suffix func(stageengine.Facts) string) []string {
	t.Helper()
	it := &item{}
	// Each step is an hour after the last: past every debounce and flap window.
	now := time.Unix(0, 0).UTC()
	engine := stageengine.New(stageengine.Options{
		Mode: stageengine.ModeEnforce, Store: stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil), Writer: it,
		WorkflowFor: func(string, string) *workflowmodel.Profile { return p },
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:         func() time.Time { return now },
	})
	f := stageengine.Facts{
		Ref: stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: number, Kind: kind}, Open: true,
		Author: stageengine.AuthorFacts{Login: "someone", Kind: authorkind.Human, Role: role},
	}
	if kind == stagelabels.PRItem {
		f.PR = &stageengine.PRFacts{HeadSHA: "head"}
	} else {
		f.Issue = &stageengine.IssueFacts{Bucket: stageengine.BucketActionable}
	}
	var out []string
	for _, s := range script {
		now = now.Add(time.Hour)
		if s.label != "" {
			it.labels = append(it.labels, s.label)
		}
		if s.set != nil {
			s.set(&f)
		}
		f.Labels = slices.Clone(it.labels)
		if kind == stagelabels.PRItem {
			lane := stageengine.SimulatedLane(f)
			if s.lane != "" {
				lane.Reason = s.lane
			}
			f.PR.Lanes = []stageengine.LaneFact{lane}
		}
		state := stageengine.DeriveFromModel(p, kind).Derive(f).ModelState
		tr, err := engine.Reconcile(context.Background(), f)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		line := fmt.Sprintf("%-26s %s: %s", s.name, tr.To, tr.Reason)
		if state != "" {
			line += " | state " + state
		}
		if target, ok := p.DispatchFor(state); ok {
			line += " | handed to " + target.Profile
			if target.Reply != "" {
				line += " on " + target.Reply
			}
		}
		if suffix != nil {
			line += " | " + suffix(f)
		}
		slices.Sort(it.labels)
		out = append(out, line+" | labels "+strings.Join(it.labels, ", "))
	}
	return out
}

// streamSuffix is the | field the stream scenario appends to every line:
// which stream the item's base branch follows under p, the merge rules
// that gives it, and — on a backport — the item it names as its origin
// (#28729). This is the text a row shows.
func streamSuffix(p *workflowmodel.Profile) func(stageengine.Facts) string {
	return func(f stageengine.Facts) string {
		res := p.StreamFor(f.PR.BaseRef)
		line := "stream: " + res.Reason
		if len(res.Gates) > 0 {
			line += "; gates " + strings.Join(res.Gates, ", ")
		}
		if res.MergeMethod != "" {
			line += "; merge " + res.MergeMethod
		}
		if f.PR.BackportOf != "" {
			line += "; backport of " + f.PR.BackportOf
		}
		return line
	}
}

// candStep is one thing that happens to a release candidate (#28730): an
// observation of a digest — the change requests in it, its own test
// results, the evidence a person promoted it — or a membership query about
// a pull request. The human actor is named where a person acts: a
// maintainer promotes, which is the ACMM cap — the hive promotes nothing
// by itself, at any level.
type candStep struct {
	name     string
	digest   string
	prs      []int
	tests    string
	promoted bool
	query    int
}

// The candidate script covers the Bluefin case: a candidate with three
// pull requests passes its tests and is promoted; a newer digest replaces
// a candidate that is still being tested; a new digest starts again, so
// results for one digest never count for another; and a pull request that
// is in no candidate.
var candidateScript = []candStep{
	{name: "digest one built with three pull requests", digest: digestOne, prs: []int{2, 3, 4}, tests: "running"},
	{name: "digest one's tests pass", digest: digestOne, prs: []int{2, 3, 4}, tests: "green"},
	{name: "a maintainer promotes digest one", digest: digestOne, prs: []int{2, 3, 4}, tests: "green", promoted: true},
	{name: "digest two built", digest: digestTwo, prs: []int{6}, tests: "running"},
	{name: "digest three replaces digest two while it is still being tested", digest: digestThree, prs: []int{7, 8}, tests: "unknown"},
	{name: "digest three's tests pass", digest: digestThree, prs: []int{7, 8}, tests: "green"},
	{name: "digest four replaces digest three, whose results never count for it", digest: digestFour, prs: []int{10}, tests: "unknown"},
	{name: "which candidate holds pull request 2", query: 2},
	{name: "a pull request that is in no candidate", query: prInNoCandidate},
}

// playCandidates runs the candidate script under p and returns a line per
// transition: which digest moved where, why, and whether it ended.
func playCandidates(t *testing.T, p *workflowmodel.Profile) []string {
	t.Helper()
	eng := stageengine.NewCandidateEngine(stageengine.CandidateOptions{
		WorkflowFor: func(string, string) *workflowmodel.Profile { return p },
		Now:         func() time.Time { return time.Unix(0, 0).UTC() },
	})
	// Each step is an hour after the last, as the item scripts are.
	now := time.Unix(0, 0).UTC()
	state := func(s string) string {
		if s == "" {
			return "none"
		}
		return s
	}
	var out []string
	for _, s := range candidateScript {
		now = now.Add(time.Hour)
		if s.query != 0 {
			recs := eng.CandidatesForPR(testOwner, testRepo, s.query)
			if len(recs) == 0 {
				out = append(out, fmt.Sprintf("%-42s pull request %d: none", s.name, s.query))
				continue
			}
			for _, rec := range recs {
				out = append(out, fmt.Sprintf("%-42s pull request %d: @%s %s", s.name, s.query, rec.Ref.Digest, state(rec.State)))
			}
			continue
		}
		f := stageengine.Facts{
			Ref:        stageengine.Ref{Owner: testOwner, Repo: testRepo, Kind: stagelabels.CandidateItem, Digest: s.digest},
			ObservedAt: now,
			Candidate:  &stageengine.CandidateFacts{PRs: s.prs, Tests: s.tests, Promoted: s.promoted},
		}
		trs, err := eng.Observe(f)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		for _, tr := range trs {
			line := fmt.Sprintf("%-42s @%s %s: %s", s.name, tr.Ref.Digest, state(tr.To), tr.Reason)
			if tr.Ended {
				line += " | ended"
			}
			out = append(out, line)
		}
	}
	return out
}

// transcript is what m does with every script. The stream section runs for
// every shipped workflow too, but a model that declares no streams — every
// one shipped today — emits none of it, so its transcript is unchanged.
func transcript(t *testing.T, m *workflowmodel.Model) string {
	t.Helper()
	p, _, err := workflowmodel.Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{"workflow " + p.Name + "@" + p.Version, "definition " + p.Hash, "level " + transcriptLevel, "", "# issue"}
	lines = append(lines, play(t, p, stagelabels.IssueItem, issueNo, stagelabels.RoleTrusted, issueScript, nil)...)
	for _, role := range []stagelabels.Role{stagelabels.RoleTrusted, stagelabels.RoleNewcomer} {
		lines = append(lines, "", "# pull request, author role "+role.Label())
		lines = append(lines, play(t, p, stagelabels.PRItem, prNo, role, prScript, nil)...)
	}
	// The stream sections run for every shipped workflow too, but a model
	// that declares no streams — every one shipped today — emits none of
	// them, so its transcript is unchanged (#28729).
	if m.DeclaresStreams() {
		for _, role := range []stagelabels.Role{stagelabels.RoleTrusted, stagelabels.RoleNewcomer} {
			lines = append(lines, "", "# pull request, streams, author role "+role.Label())
			lines = append(lines, play(t, p, stagelabels.PRItem, prNo, role, streamScript, streamSuffix(p))...)
		}
	}
	// The release-candidate script runs for every shipped workflow too, but
	// a workflow that declares no candidates (hive-default and every
	// unedited copy of it) records nothing, so its transcript keeps no
	// section for it (#28730).
	if p.Candidates != nil {
		lines = append(lines, "", "# release candidate")
		lines = append(lines, playCandidates(t, p)...)
	}
	return strings.Join(lines, "\n") + "\n"
}

// TestWorkflowsKeepTheirBehaviour runs every shipped workflow through the
// shared engine. A failure names the workflow that moved and the step.
func TestWorkflowsKeepTheirBehaviour(t *testing.T) {
	all := registered(t)
	for key, m := range all {
		t.Run(key, func(t *testing.T) {
			got, path := transcript(t, m), filepath.Join("testdata", key+".golden")
			if os.Getenv(updateGoldenEnv) != "" {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("no transcript for %s (set %s=1 to write it): %v", key, updateGoldenEnv, err)
			}
			gotLines, wantLines := strings.Split(got, "\n"), strings.Split(string(want), "\n")
			for i := range max(len(gotLines), len(wantLines)) {
				var g, w string
				if i < len(gotLines) {
					g = gotLines[i]
				}
				if i < len(wantLines) {
					w = wantLines[i]
				}
				if g != w {
					t.Errorf("workflow %s moved (%s:%d)\n  was: %s\n  now: %s", key, path, i+1, w, g)
				}
			}
		})
	}
	// A workflow dropped from the build must not leave its transcript behind.
	files, err := filepath.Glob("testdata/*.golden")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if key := strings.TrimSuffix(filepath.Base(f), ".golden"); all[key] == nil {
			t.Errorf("%s belongs to no shipped workflow", f)
		}
	}
}

// TestShippedWorkflowsDeclareNoStreams pins the rollback story of
// hivecommons/hive#28729: no workflow this repository ships declares a
// branch or release stream, so every golden transcript above is the
// byte-identical transcript of a workflow without streams and removing the
// feature changes none of them. hive-default's bundle declares none of it;
// the first shipped workflow that wants streams gains the stream section in
// its transcript in the pull request that means to change it.
func TestShippedWorkflowsDeclareNoStreams(t *testing.T) {
	for key, m := range registered(t) {
		if m.DeclaresStreams() {
			t.Errorf("workflow %s declares streams; its transcript must gain the stream section in the pull request that adds them", key)
		}
	}
}

// streamedLifecycle is the hive's own lifecycle with branch streams
// declared on it (hivecommons/hive#28729): the shape a workflow takes when
// one process governs a main line and its release lines. The streams name
// the gates hive-default already declares, so the model compiles without
// touching anything else. "release/*" (the releases stream) and
// "release/6.x" (the pinned stream) are deliberately allowed to overlap at
// runtime: the compiler refuses the same branch spelled twice, not two
// patterns that can meet, and the resolution below fails closed when they
// do.
func streamedLifecycle() *workflowmodel.Model {
	m := hivedefault.Generate()
	m.Metadata.Name = "streamed-lifecycle"
	m.Spec.Meta.Version = "1"
	m.Spec.Streams = []workflowmodel.Stream{
		{ID: "main", Label: "Main", Branches: []string{"main"}, MergeMethod: workflowmodel.StreamMergeSquash},
		{ID: "testing", Label: "Testing", Branches: []string{"testing"}, MergeMethod: workflowmodel.StreamMergeMerge, Gates: []string{"maintainer-approve"}},
		{ID: "lts", Label: "Long-term support", Branches: []string{"lts"}, MergeMethod: workflowmodel.StreamMergeRebase, Gates: []string{"maintainer-decision"}},
		{ID: "releases", Label: "Releases", Branches: []string{"release/*"}, MergeMethod: workflowmodel.StreamMergeSquash},
		{ID: "pinned", Label: "Pinned release", Branches: []string{"release/6.x"}, Gates: []string{"maintainer-approve"}},
	}
	return m
}

// TestStreamScenarios holds the engine to the acceptance scenarios of
// hivecommons/hive#28729. Each scenario names the ACMM level the transcript
// header pins (L6, #28679's record of the assumption until the level
// becomes an evaluator input) and runs for a trusted and a newcomer opener;
// the level and the ACMM cap hold for the whole repository, and a stream can
// only be stricter than the level, never looser.
func TestStreamScenarios(t *testing.T) {
	m := streamedLifecycle()
	p, diags, err := workflowmodel.Compile(m)
	if err != nil {
		t.Fatalf("%v %+v", err, diags)
	}

	// The same pull request against two streams with different gates and
	// merge methods: each stream's own rules decide, never the main
	// branch's looser ones.
	main := p.StreamFor("main")
	if main.Stream == nil || main.Stream.ID != "main" || main.MergeMethod != workflowmodel.StreamMergeSquash || len(main.Gates) != 0 {
		t.Fatalf("main resolution = %+v", main)
	}
	testingStream := p.StreamFor("testing")
	if testingStream.Stream == nil || testingStream.Stream.ID != "testing" || testingStream.MergeMethod != workflowmodel.StreamMergeMerge {
		t.Fatalf("testing resolution = %+v", testingStream)
	}
	if len(testingStream.Gates) != 1 || testingStream.Gates[0] != "maintainer-approve" {
		t.Fatalf("testing gates = %v", testingStream.Gates)
	}

	// A base branch that matches no stream gets the strictest rules in
	// the workflow — every stream's gates, no merge method, so a person
	// merges — and the row says so.
	none := p.StreamFor("scratch")
	if none.Stream != nil || !none.Strictest || none.MergeMethod != "" {
		t.Fatalf("no-match resolution = %+v", none)
	}
	if len(none.Gates) != 2 || none.Gates[0] != "maintainer-approve" || none.Gates[1] != "maintainer-decision" {
		t.Fatalf("strictest gates = %v", none.Gates)
	}
	if !strings.Contains(none.Reason, "scratch") || !strings.Contains(none.Reason, "matches no stream") {
		t.Fatalf("no-match reason = %q", none.Reason)
	}

	// A base branch that matches two streams fails closed the same way
	// and names both, so the overlap is visible and fixable.
	two := p.StreamFor("release/6.x")
	if two.Stream != nil || !two.Strictest {
		t.Fatalf("two-match resolution = %+v", two)
	}
	if !strings.Contains(two.Reason, "releases") || !strings.Contains(two.Reason, "pinned") {
		t.Fatalf("two-match reason = %q", two.Reason)
	}

	// A backport follows the stream of its base branch like any item and
	// names the item it comes from: the fact the gates will be read
	// against once the evaluator enforces merge rules (#28660).
	backport := p.StreamFor("release/6.1")
	if backport.Stream == nil || backport.Stream.ID != "releases" {
		t.Fatalf("backport base resolution = %+v", backport)
	}
	f := stageengine.Facts{Ref: stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem},
		PR: &stageengine.PRFacts{BaseRef: "release/6.1", BackportOf: testOwner + "/" + testRepo + "#1"}}
	if got, ok := stageengine.ScalarFact(f, "pr.backport_of"); !ok || got != testOwner+"/"+testRepo+"#1" {
		t.Fatalf("pr.backport_of = %q %v", got, ok)
	}

	// The scenarios as the conformance suite runs them for every shipped
	// workflow, at the level the transcript pins and for both opener
	// roles: the lines a row shows.
	for _, role := range []stagelabels.Role{stagelabels.RoleTrusted, stagelabels.RoleNewcomer} {
		lines := play(t, p, stagelabels.PRItem, prNo, role, streamScript, streamSuffix(p))
		var sawNoMatch, sawTwoMatch, sawBackport bool
		for _, line := range lines {
			if strings.Contains(line, "matches no stream") {
				sawNoMatch = true
			}
			if strings.Contains(line, "matches streams releases, pinned") {
				sawTwoMatch = true
			}
			if strings.Contains(line, "backport of "+testOwner+"/"+testRepo+"#1") && strings.Contains(line, "follows stream releases") {
				sawBackport = true
			}
		}
		if !sawNoMatch || !sawTwoMatch || !sawBackport {
			t.Fatalf("role %s: stream lines miss a scenario (no-match %v, two-match %v, backport %v):\n%s",
				role.Label(), sawNoMatch, sawTwoMatch, sawBackport, strings.Join(lines, "\n"))
		}
	}
}
