package conformance

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// Time as a condition (hivecommons/hive#28728), run for every shipped
// workflow: a 48 hour soak that ends on a weekly release day, a freeze
// window in which nothing moves, and a change of clocks. Each workflow gets
// two declared stages (201 soaking, 202 released) and override rules that
// read the clock; the built-in rules cover everything else, so the
// shipped behaviour the transcripts pin is untouched.

const (
	soakingLabel  = "stage/201-soaking"
	releasedLabel = "stage/202-released"
)

// soakRules: an item stays released once released; a soaking item is
// released when it has soaked 48 hours and the release window is open; an
// item marked ship-it starts to soak. A soaked open pull request is
// "released" as well, so the cap scenario below can check that the stage
// is all the clock changes.
func soakRules() []workflowmodel.Rule {
	return []workflowmodel.Rule{
		{ID: "stays-released", State: "conformance-released", When: []workflowmodel.Predicate{
			{Fact: "labels", Op: workflowmodel.OpHas, Value: releasedLabel},
		}},
		{ID: "release", Kind: workflowmodel.KindIssue, State: "conformance-released", When: []workflowmodel.Predicate{
			{Fact: "labels", Op: workflowmodel.OpHas, Value: soakingLabel},
			{Fact: workflowmodel.FactStateAge, Op: workflowmodel.OpAtLeast, Value: "48h"},
			{Fact: workflowmodel.FactTimeWindow, Op: workflowmodel.OpIn, Value: "release-day"},
		}},
		{ID: "soak", Kind: workflowmodel.KindIssue, State: "conformance-soaking", When: []workflowmodel.Predicate{
			{Fact: "labels", Op: workflowmodel.OpHas, Value: "ship-it"},
		}},
		{ID: "pr-soaked", Kind: workflowmodel.KindPR, State: "conformance-released", When: []workflowmodel.Predicate{
			{Fact: "open", Op: workflowmodel.OpTrue},
			{Fact: workflowmodel.FactStateAge, Op: workflowmodel.OpAtLeast, Value: "48h"},
		}},
	}
}

func timedWorkflow(t *testing.T, shipped *workflowmodel.Model, restartOnPush bool) *workflowmodel.Profile {
	t.Helper()
	model := *shipped
	model.Spec.Engine = workflowmodel.CurrentEngineContract
	owner := shipped.Spec.States[0].Owner
	both := []workflowmodel.ItemKind{workflowmodel.KindIssue, workflowmodel.KindPR}
	model.Spec.States = append(slices.Clone(shipped.Spec.States),
		workflowmodel.State{ID: "conformance-soaking", Label: "Soaking", Owner: owner,
			Lifecycle: workflowmodel.StateLifecycle{Number: 201, StageLabel: soakingLabel, Kinds: both}},
		workflowmodel.State{ID: "conformance-released", Label: "Released", Owner: owner, Type: workflowmodel.StateFinal,
			Lifecycle: workflowmodel.StateLifecycle{Number: 202, StageLabel: releasedLabel, Kinds: both}},
	)
	model.Spec.Columns = append(slices.Clone(shipped.Spec.Columns),
		workflowmodel.Column{ID: "conformance-released", Label: "Released", Terminal: true,
			States: []string{"conformance-soaking", "conformance-released"}},
	)
	model.Spec.Time = &workflowmodel.TimeSpec{
		Zone: "America/New_York",
		Windows: []workflowmodel.Window{
			{ID: "release-day", Days: []string{"tue"}, From: "09:00", To: "17:00"},
			{ID: "release-freeze", Start: "2027-01-18", End: "2027-01-21"},
		},
		Freeze:        []string{"release-freeze"},
		RestartOnPush: restartOnPush,
	}
	model.Spec.Derivation = workflowmodel.Derivation{Mode: workflowmodel.DerivationOverrides, Rules: soakRules()}
	profile, diags, err := workflowmodel.Compile(&model)
	if err != nil {
		t.Fatalf("%v %+v", err, diags)
	}
	return profile
}

func soakIssue(labels ...string) stageengine.Facts {
	return stageengine.Facts{
		Ref: stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: issueNo, Kind: stagelabels.IssueItem}, Open: true,
		Issue:  &stageengine.IssueFacts{Bucket: stageengine.BucketActionable},
		Author: stageengine.AuthorFacts{Login: "scanner", SelfAuthored: true, Role: stagelabels.RoleTrusted},
		Labels: labels,
	}
}

func utc(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// soakPass is one reconcile pass: when it runs and the stage label the
// item must carry after it.
type soakPass struct {
	at   string
	want string
}

// runSoak runs one issue marked ship-it through the reconciler at the
// passes' times. restartBefore names the pass before which the hive
// restarts: the stage store is saved and a new reconciler loads it; -1
// never restarts.
func runSoak(t *testing.T, p *workflowmodel.Profile, restartBefore int, passes []soakPass) []string {
	t.Helper()
	it := &item{labels: []string{"ship-it"}}
	path := filepath.Join(t.TempDir(), "stages.json")
	var now time.Time
	clock := func() time.Time { return now }
	store := stagelabels.NewStore(path, clock)
	engine := func(s *stagelabels.Store) stageengine.Reconciler {
		return stageengine.New(stageengine.Options{
			Mode: stageengine.ModeEnforce, Store: s, Writer: it,
			WorkflowFor: func(string, string) *workflowmodel.Profile { return p },
			Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now:         clock,
		})
	}
	r := engine(store)
	var lines []string
	for i, pass := range passes {
		if i == restartBefore {
			if err := store.Save(); err != nil {
				t.Fatal(err)
			}
			store = stagelabels.NewStore(path, clock)
			if err := store.Load(); err != nil {
				t.Fatal(err)
			}
			r = engine(store)
			lines = append(lines, "hive restarts")
		}
		now = utc(t, pass.at)
		f := soakIssue(slices.Clone(it.labels)...)
		f.ObservedAt = now
		tr, err := r.Reconcile(context.Background(), f)
		if err != nil {
			t.Fatalf("%s: %v", pass.at, err)
		}
		current := stagelabels.Current(it.labels)
		label := ""
		for _, l := range it.labels {
			if s, ok := stagelabels.StageOfLabel(l); ok && s == current {
				label = l
			}
		}
		if label != pass.want {
			t.Errorf("%s: the item carries %q (%s), want %q; labels %v", pass.at, label, tr.Reason, pass.want, it.labels)
		}
		lines = append(lines, fmt.Sprintf("%s %s: %s", pass.at, label, tr.Reason))
	}
	return lines
}

func TestShippedWorkflowsWithTimeConditions(t *testing.T) {
	for name, shipped := range registered(t) {
		t.Run(name, func(t *testing.T) {
			p := timedWorkflow(t, shipped, false)

			// L6/scanner: the engine takes no level; the hive's own scanner
			// opened the item. Sunday 09:00 in New York, marked ship-it.
			t.Run(transcriptLevel+"/scanner/48h soak, restart in between", func(t *testing.T) {
				runSoak(t, p, 2, []soakPass{
					{"2027-01-10T14:00:00Z", soakingLabel},  // Sun 09:00 EST: starts to soak
					{"2027-01-12T13:00:00Z", soakingLabel},  // Tue 08:00 EST, 47h: too early
					{"2027-01-12T14:00:00Z", releasedLabel}, // Tue 09:00 EST, exactly 48h, after a restart
					{"2027-01-12T15:00:00Z", releasedLabel}, // stays released
				})
			})
			t.Run(transcriptLevel+"/scanner/soaked on a Wednesday waits for Tuesday", func(t *testing.T) {
				runSoak(t, p, -1, []soakPass{
					{"2027-01-11T14:00:00Z", soakingLabel},  // Mon 09:00 EST
					{"2027-01-13T15:00:00Z", soakingLabel},  // Wed: soaked, not release day
					{"2027-01-19T13:59:00Z", soakingLabel},  // Tue 08:59 EST, and frozen
					{"2027-01-26T14:00:00Z", releasedLabel}, // next Tuesday 09:00 EST
				})
			})
			t.Run(transcriptLevel+"/scanner/freeze window holds a soaked item", func(t *testing.T) {
				runSoak(t, p, -1, []soakPass{
					{"2027-01-17T14:00:00Z", soakingLabel},  // Sun 09:00 EST
					{"2027-01-19T15:00:00Z", soakingLabel},  // Tue 10:00 EST: soaked, release day, frozen
					{"2027-01-26T14:00:00Z", releasedLabel}, // after the freeze
				})
			})
			t.Run(transcriptLevel+"/scanner/change of clocks", func(t *testing.T) {
				runSoak(t, p, -1, []soakPass{
					{"2027-03-14T13:00:00Z", soakingLabel},  // Sun 09:00 EDT, the day clocks change
					{"2027-03-16T12:59:00Z", soakingLabel},  // Tue 08:59 EDT: 09:00 EST would be open
					{"2027-03-16T13:00:00Z", releasedLabel}, // Tue 09:00 EDT, 48 real hours
				})
			})

			t.Run(transcriptLevel+"/scanner/freeze lets a person's act through", func(t *testing.T) {
				frozen := utc(t, "2027-01-19T15:00:00Z")
				entered := frozen.Add(-72 * time.Hour)
				f := soakIssue(soakingLabel)
				f.ObservedAt, f.Clock.EnteredAt = frozen, entered
				d := stageengine.DeriveFromModel(p, stagelabels.IssueItem)
				if dec := d.Derive(f); !dec.Abstain || !strings.Contains(dec.Reason, "freeze window release-freeze") {
					t.Fatalf("a soaked item moved during the freeze: %+v", dec)
				}
				held := f
				held.Park.Holds, held.Issue = []string{"hold"}, &stageengine.IssueFacts{Bucket: stageengine.BucketActionable, HoldLabel: "hold"}
				if dec := d.Derive(held); dec.Stage != stagelabels.Excluded {
					t.Fatalf("a person's hold did not show during the freeze: %+v", dec)
				}
				closed := f
				closed.Open = false
				if dec := d.Derive(closed); dec.Abstain && strings.Contains(dec.Reason, "freeze") {
					t.Fatalf("closing the item was held back by the freeze: %+v", dec)
				}
				fresh := soakIssue("ship-it")
				fresh.ObservedAt = frozen
				if dec := d.Derive(fresh); dec.Abstain || dec.Label() != soakingLabel {
					t.Fatalf("an item with no stage yet could not take its first one: %+v", dec)
				}
				// Evaluate agrees: the item stays where it is and the hive waits.
				ef, cap := stageengine.EvalFactsFromEngine(f, 6, nil)
				cap.Opener.Agent = "scanner"
				v := stageengine.Evaluate(p, ef, cap)
				if v.Stage.Label != soakingLabel || v.Next.Kind != stageengine.ActionWait || v.Ready {
					t.Fatalf("Evaluate moved a frozen item: %s", verdictLine(v))
				}
			})

			t.Run(transcriptLevel+"/scanner/new commit restarts the soak when the workflow says so", func(t *testing.T) {
				restart := timedWorkflow(t, shipped, true)
				now := utc(t, "2027-01-12T14:00:00Z")
				f := soakIssue(soakingLabel)
				f.ObservedAt = now
				f.Clock.EnteredAt, f.Clock.HeadAt = now.Add(-48*time.Hour), now.Add(-24*time.Hour)
				if got := stageengine.DeriveFromModel(p, stagelabels.IssueItem).Derive(f).Label(); got != releasedLabel {
					t.Fatalf("without restartOnPush a push restarted the soak: %q", got)
				}
				if got := stageengine.DeriveFromModel(restart, stagelabels.IssueItem).Derive(f).Label(); got != soakingLabel {
					t.Fatalf("with restartOnPush a push during the soak did not restart it: %q", got)
				}
			})

			t.Run("unknown time is not yet", func(t *testing.T) {
				f := soakIssue(soakingLabel)
				f.ObservedAt = utc(t, "2027-01-12T14:00:00Z")
				if got := stageengine.DeriveFromModel(p, stagelabels.IssueItem).Derive(f).Label(); got != soakingLabel {
					t.Fatalf("an item with no recorded entry time skipped its soak: %q", got)
				}
			})
		})
	}
}

// The end of a wait never allows what the level does not: at every ACMM
// level and for each opener, a soaked pull request's verdict differs from
// the same workflow without time only in its stage. Where a person has to
// act, time only makes the item ready for them.
func TestTimeConditionsKeepTheACMMCap(t *testing.T) {
	for name, shipped := range registered(t) {
		timed := timedWorkflow(t, shipped, false)
		plain := *shipped
		plain.Spec.Engine = workflowmodel.CurrentEngineContract
		base, _, err := workflowmodel.Compile(&plain)
		if err != nil {
			t.Fatal(err)
		}
		now := utc(t, "2027-01-12T14:00:00Z")
		for level := 1; level <= 6; level++ {
			for _, opener := range []string{"scanner", "quality", "redteam", "outreach"} {
				for _, prep := range []struct {
					name  string
					facts func(string) stageengine.Facts
				}{{"finished", finishedPRFacts}, {"unreviewed", unreviewedPRFacts}} {
					t.Run(fmt.Sprintf("%s/L%d/%s/%s", name, level, opener, prep.name), func(t *testing.T) {
						f := prep.facts(opener)
						f.ObservedAt = now
						f.Clock.EnteredAt = now.Add(-72 * time.Hour)
						want := evaluatePRAt(base, f, level, opener, true)
						got := evaluatePRAt(timed, f, level, opener, true)
						if !reflect.DeepEqual(got.Next, want.Next) || got.Ready != want.Ready ||
							!reflect.DeepEqual(got.Ask, want.Ask) || !reflect.DeepEqual(got.Hold, want.Hold) {
							t.Fatalf("the end of a soak changed what the level allows:\n got  %s\n want %s", verdictLine(got), verdictLine(want))
						}
					})
				}
			}
		}
	}
}
