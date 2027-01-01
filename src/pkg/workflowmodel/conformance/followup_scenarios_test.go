package conformance

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The follow-up scenarios of hivecommons/hive#28727, run for every shipped
// workflow through the same engine the behaviour transcripts use. The issue's
// acceptance bullets live here as one choreography per declared bookkeeping
// action: the action runs once for its state change, a duplicate observation
// and a restart do not repeat it, leaving the state and entering it again
// runs it anew, the rollback switch journals and logs without running, and
// an action the write-back gate holds below the repository's level is
// marked in the journal so it never reads as one that ran. The ACMM cap
// itself — which level admits which action kind, and on whose item — is the
// scenario table's follow-up section (scenarios_test.go), which names the
// level and the opener as #28679 asks. A workflow that declares no
// bookkeeping (hive-default, bluefin-default) runs the same choreography and
// must journal nothing, which is why their transcripts do not change.

// followUpScript is one drivable bookkeeping declaration: the effect, the
// transition that enters its state, and the facts that fire the event.
type followUpScript struct {
	effect     workflowmodel.Effect
	from, to   string
	kind       stagelabels.Item
	baseLabels []string // labels the facts carry so the event fires
	set        func(f *stageengine.Facts)
}

// followUpRecorder is the forge adapter the scenarios install: it records
// every request and answers the way pkg/github's ApplyWorkflowFollowUp does
// for the case under test — run, or held (the write-back gate below the
// repository's level). Label effects are recorded but not applied: whose
// label write feeds the next derivation is the chain-suppression contract
// the stageengine package pins with a profile built for it; these scenarios
// pin the journal's once-per-visit contract, which a label mutation of its
// own would muddy.
type followUpRecorder struct {
	seen []stageengine.FollowUpRequest
	mode string // "run" or "held"
}

func (r *followUpRecorder) ApplyWorkflowFollowUp(_ context.Context, req stageengine.FollowUpRequest) (stageengine.FollowUpResult, error) {
	r.seen = append(r.seen, req)
	if r.mode == "held" {
		return stageengine.FollowUpResult{Held: true}, nil
	}
	return stageengine.FollowUpResult{}, nil
}

// drivableFollowUpScripts lists the workflow's bookkeeping declarations the
// choreography can enter: one that fires on an event whose fact the scenario
// can satisfy on a transition between two states the model declares. A
// declaration it cannot drive (a time-window event, say) is skipped, not
// failed: the compiled vocabulary and the gate rows still cover it.
func drivableFollowUpScripts(p *workflowmodel.Profile) []followUpScript {
	var out []followUpScript
	for _, effect := range p.Bookkeeping {
		for _, tr := range p.Transitions {
			if tr.On != effect.On {
				continue
			}
			s, ok := followUpScriptFor(p, effect, tr)
			if ok {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func followUpScriptFor(p *workflowmodel.Profile, effect workflowmodel.Effect, tr workflowmodel.Transition) (followUpScript, bool) {
	var event *workflowmodel.Event
	for i := range p.Events {
		if p.Events[i].ID == tr.On {
			event = &p.Events[i]
			break
		}
	}
	if event == nil {
		return followUpScript{}, false
	}
	s := followUpScript{effect: effect, from: tr.From, to: tr.To}
	to, from := p.States[tr.To], p.States[tr.From]
	if to == nil || from == nil {
		return followUpScript{}, false
	}
	if stateForKind(to, workflowmodel.KindPR) && stateForKind(from, workflowmodel.KindPR) {
		s.kind = stagelabels.PRItem
	} else if stateForKind(to, workflowmodel.KindIssue) && stateForKind(from, workflowmodel.KindIssue) {
		s.kind = stagelabels.IssueItem
	} else {
		return followUpScript{}, false
	}
	if to.Lifecycle.Number != 0 {
		stage, ok := stagelabels.StageAtNumber(to.Lifecycle.Number)
		if !ok || !stage.Applies(s.kind) {
			return followUpScript{}, false
		}
	}
	if from.Lifecycle.Number != 0 {
		stage, ok := stagelabels.StageAtNumber(from.Lifecycle.Number)
		if !ok || !stage.Applies(s.kind) {
			return followUpScript{}, false
		}
	}
	if !followUpFacts(&s, event.Fact) {
		return followUpScript{}, false
	}
	return s, true
}

// stateForKind reports whether st applies to items of kind (an empty Kinds
// list applies to both).
func stateForKind(st *workflowmodel.State, kind workflowmodel.ItemKind) bool {
	if len(st.Lifecycle.Kinds) == 0 {
		return true
	}
	return slices.Contains(st.Lifecycle.Kinds, kind) || slices.Contains(st.Lifecycle.Kinds, workflowmodel.KindAny)
}

// followUpFacts extends the script's facts so pred holds, the way the forge
// event's cause would: a label predicate adds the label, a boolean or scalar
// predicate sets the fact. It reports false for a predicate the scenario
// cannot satisfy.
func followUpFacts(s *followUpScript, pred workflowmodel.Predicate) bool {
	switch workflowmodel.Facts[pred.Fact] {
	case workflowmodel.FactSet:
		if pred.Fact != "labels" || pred.Op != workflowmodel.OpHas {
			return false
		}
		s.baseLabels = append(s.baseLabels, pred.Value)
		return true
	case workflowmodel.FactBool:
		want := pred.Op == workflowmodel.OpTrue
		return followUpBool(s, pred.Fact, want)
	case workflowmodel.FactScalar:
		if pred.Op != workflowmodel.OpIs {
			return false
		}
		return followUpScalar(s, pred.Fact, pred.Value)
	}
	return false
}

func followUpBool(s *followUpScript, name string, want bool) bool {
	switch name {
	case "open":
		return followUpSet(s, func(f *stageengine.Facts) { f.Open = want })
	case "merged":
		return followUpSet(s, func(f *stageengine.Facts) { f.Merged = want })
	case "draft":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.Draft = want })
	case "hold":
		return followUpSet(s, func(f *stageengine.Facts) {
			if want {
				f.Park.Holds = []string{"hold"}
			} else {
				f.Park.Holds = nil
			}
		})
	case "issue.claimed":
		return followUpIssue(s, func(i *stageengine.IssueFacts) {
			if want {
				i.Claim = &stageengine.ClaimFact{Holder: "worker"}
			} else {
				i.Claim = nil
			}
		})
	case "issue.covered":
		return followUpIssue(s, func(i *stageengine.IssueFacts) {
			if want {
				i.CoveringPR = &stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: prNo, Kind: stagelabels.PRItem}
			} else {
				i.CoveringPR = nil
			}
		})
	case "issue.stalled":
		return followUpIssue(s, func(i *stageengine.IssueFacts) { i.Stalled = want })
	case "pr.changes_requested":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.ChangesRequested = want })
	case "pr.conflicting":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.Conflicting = want })
	case "pr.head_fresh":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.HeadFresh = want })
	}
	return false
}

func followUpScalar(s *followUpScript, name, value string) bool {
	switch name {
	case "author.kind", "author.login", "pipeline.status":
		return true // the scenario's facts already answer these
	case "origin":
		return followUpSet(s, func(f *stageengine.Facts) { f.Origin = value })
	case "pr.base":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.BaseRef = value })
	case "pr.checks":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.Checks = stageengine.ParseChecks(value) })
	case "pr.review":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.Review.State = stageengine.ParseReview(value) })
	case "pr.dco":
		return followUpPR(s, func(pr *stageengine.PRFacts) { pr.DCO = stageengine.ParseDCO(value) })
	case "issue.bucket":
		return followUpIssue(s, func(i *stageengine.IssueFacts) { i.Bucket = stageengine.IssueBucket(value) })
	}
	return false
}

func followUpSet(s *followUpScript, f func(*stageengine.Facts)) bool {
	s.set = f
	return true
}

func followUpPR(s *followUpScript, f func(*stageengine.PRFacts)) bool {
	return followUpSet(s, func(fs *stageengine.Facts) {
		if fs.PR == nil {
			fs.PR = &stageengine.PRFacts{}
		}
		f(fs.PR)
	})
}

func followUpIssue(s *followUpScript, f func(*stageengine.IssueFacts)) bool {
	return followUpSet(s, func(fs *stageengine.Facts) {
		if fs.Issue == nil {
			fs.Issue = &stageengine.IssueFacts{}
		}
		f(fs.Issue)
	})
}

// forcedStateDeriver derives every item into the state the choreography
// currently forces, with the profile the engine must journal against. It is
// decisionFor (pkg/stageengine/workflow.go) with the state supplied by the
// script instead of the model's rules, so the follow-up pipeline — observe,
// journal, apply, record — runs exactly as production does.
func forcedStateDeriver(p *workflowmodel.Profile, kind stagelabels.Item, state *string) stageengine.Deriver {
	return stageengine.DeriverFunc(kind, func(f stageengine.Facts) stageengine.Decision {
		st := p.States[*state]
		if st == nil {
			return stageengine.Decision{Abstain: true, Reason: "follow-up scenario: no state"}
		}
		dec := stageengine.Decision{
			Reason: "follow-up scenario", Kind: f.Author.Kind, Role: f.Author.Role,
			ModelState: *state, ModelProfile: p,
		}
		if st.Lifecycle.Number == 0 {
			dec.Terminal = p.Terminal[*state]
			return dec
		}
		stage, ok := stagelabels.StageAtNumber(st.Lifecycle.Number)
		if !ok || !stage.Applies(kind) {
			return stageengine.Decision{Abstain: true, Reason: "follow-up scenario: state has no stage for this kind"}
		}
		dec.Stage, dec.StageLabel = stage, st.Lifecycle.StageLabel
		return dec
	})
}

// followUpHarness drives one script through the real engine, the way a sweep
// (or a restarted process) would: one item, one store file, a forced state
// per reconcile and an hour between passes so no debounce or flap window
// the engine also runs can hold a move back.
type followUpHarness struct {
	script       followUpScript
	store        *stagelabels.Store
	path         string
	rec          *followUpRecorder
	writer       *item
	now          func() time.Time
	advanceClock func()
	state        string
	engine       stageengine.Reconciler
}

func newFollowUpHarness(t *testing.T, p *workflowmodel.Profile, s followUpScript, enabledFor func(string) bool, mode string) *followUpHarness {
	t.Helper()
	h := &followUpHarness{
		script: s, path: filepath.Join(t.TempDir(), stagelabels.StateFile),
		rec: &followUpRecorder{mode: mode}, writer: &item{labels: append([]string(nil), s.baseLabels...)},
	}
	clock := time.Unix(0, 0).UTC()
	h.now = func() time.Time { return clock }
	h.advanceClock = func() { clock = clock.Add(time.Hour) }
	h.store = stagelabels.NewStore(h.path, h.now)
	h.state = s.from
	h.engine = h.newEngine(p, h.store, enabledFor)
	return h
}

func (h *followUpHarness) newEngine(p *workflowmodel.Profile, store *stagelabels.Store, enabledFor func(string) bool) stageengine.Reconciler {
	state := &h.state
	return stageengine.New(stageengine.Options{
		Mode: stageengine.ModeEnforce, Store: store, Writer: h.writer,
		Issue:     forcedStateDeriver(p, stagelabels.IssueItem, state),
		PR:        forcedStateDeriver(p, stagelabels.PRItem, state),
		FollowUps: h.rec, FollowUpsEnabledFor: enabledFor,
		Now:    h.now,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

// reconcile drives one pass with the item forced into state.
func (h *followUpHarness) reconcile(t *testing.T, p *workflowmodel.Profile, state string) {
	t.Helper()
	h.state = state
	h.advanceClock()
	f := stageengine.Facts{
		Ref: stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: issueNo, Kind: h.script.kind}, Open: true,
		Author: stageengine.AuthorFacts{Login: "someone", Kind: authorkind.Human, Role: stagelabels.RoleTrusted},
		Labels: slices.Clone(h.writer.labels),
	}
	if h.script.kind == stagelabels.PRItem {
		f.PR = &stageengine.PRFacts{HeadSHA: "head"}
	} else {
		f.Issue = &stageengine.IssueFacts{Bucket: stageengine.BucketActionable}
	}
	if h.script.set != nil {
		h.script.set(&f)
	}
	if _, err := h.engine.Reconcile(context.Background(), f); err != nil {
		t.Fatalf("reconcile into %s: %v", state, err)
	}
}

// journal reads the item's journalled follow-ups from the store.
func (h *followUpHarness) journal(key string) []stagelabels.WorkflowFollowUp {
	rec, ok := h.store.Get(key)
	if !ok {
		return nil
	}
	return rec.FollowUps
}

// TestWorkflowFollowUpScenarios runs the #28727 acceptance choreography for
// every bookkeeping declaration of every shipped workflow.
func TestWorkflowFollowUpScenarios(t *testing.T) {
	for key, m := range registered(t) {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			scripts := drivableFollowUpScripts(p)
			if len(p.Bookkeeping) == 0 {
				// A workflow that declares none of this drives nothing: the
				// unchanged transcripts above are the promise that its items
				// journal no follow-ups.
				if len(scripts) != 0 {
					t.Fatalf("no bookkeeping declared but %d scripts are drivable", len(scripts))
				}
				return
			}
			if len(scripts) == 0 {
				t.Fatalf("%s declares %d bookkeeping actions but no scenario can drive one", key, len(p.Bookkeeping))
			}
			for _, s := range scripts {
				t.Run(s.effect.On+" "+s.effect.Action, func(t *testing.T) {
					itemKey := stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: issueNo, Kind: s.kind}.Key()

					// The action runs once for its state change and is
					// journalled before it does.
					run := newFollowUpHarness(t, p, s, nil, "run")
					run.reconcile(t, p, s.from)
					if got := run.journal(itemKey); len(got) != 0 {
						t.Fatalf("state entry journalled %+v before the change", got)
					}
					run.reconcile(t, p, s.to)
					if len(run.rec.seen) != 1 {
						t.Fatalf("entry ran %d actions, want exactly 1: %+v", len(run.rec.seen), run.rec.seen)
					}
					req := run.rec.seen[0]
					if !req.Run || req.Effect.Action != s.effect.Action || req.From != s.from || req.To != s.to {
						t.Fatalf("request %+v, want a run of %s on %s→%s", req, s.effect.Action, s.from, s.to)
					}
					if got := run.journal(itemKey); len(got) != 1 || got[0].DryRun || got[0].Held {
						t.Fatalf("journal %+v, want one ran entry", got)
					}

					// The rollback switch journals and logs but runs none.
					dry := newFollowUpHarness(t, p, s, func(string) bool { return false }, "run")
					dry.reconcile(t, p, s.from)
					dry.reconcile(t, p, s.to)
					if len(dry.rec.seen) != 1 || dry.rec.seen[0].Run {
						t.Fatalf("rollback switch requests = %+v, want one dry-run request", dry.rec.seen)
					}
					if got := dry.journal(itemKey); len(got) != 1 || !got[0].DryRun {
						t.Fatalf("rollback journal %+v, want one dry-run entry", got)
					}

					// An action the gate holds below the repository's level
					// is marked in the journal, never read as one that ran.
					held := newFollowUpHarness(t, p, s, nil, "held")
					held.reconcile(t, p, s.from)
					held.reconcile(t, p, s.to)
					if len(held.rec.seen) != 1 {
						t.Fatalf("held entry saw %d actions, want 1: %+v", len(held.rec.seen), held.rec.seen)
					}
					if got := held.journal(itemKey); len(got) != 1 || !got[0].Held || got[0].DryRun {
						t.Fatalf("held journal %+v, want one held entry", got)
					}
				})
			}
		})
	}
}

// TestWorkflowFollowUpJournalSurvivesRestartAndReEntry pins the durability
// half of the contract: the same state seen again (a duplicate event, a
// restarted process) does not repeat the action, and leaving the state and
// entering it again starts a new visit that does.
func TestWorkflowFollowUpJournalSurvivesRestartAndReEntry(t *testing.T) {
	for key, m := range registered(t) {
		t.Run(key, func(t *testing.T) {
			p, _, err := workflowmodel.Compile(m)
			if err != nil {
				t.Fatal(err)
			}
			scripts := drivableFollowUpScripts(p)
			if len(scripts) == 0 {
				return
			}
			s := scripts[0]
			h := newFollowUpHarness(t, p, s, nil, "run")
			itemKey := stageengine.Ref{Owner: testOwner, Repo: testRepo, Number: issueNo, Kind: s.kind}.Key()
			h.reconcile(t, p, s.from)
			h.reconcile(t, p, s.to)
			if len(h.rec.seen) != 1 {
				t.Fatalf("entry ran %d actions, want 1: %+v", len(h.rec.seen), h.rec.seen)
			}
			// The same event seen again changes nothing.
			h.reconcile(t, p, s.to)
			if len(h.rec.seen) != 1 {
				t.Fatalf("duplicate observation repeated the action: %+v", h.rec.seen)
			}
			// A restarted process reads the same journal.
			restarted := stagelabels.NewStore(h.path, h.now)
			if err := restarted.Load(); err != nil {
				t.Fatalf("reload: %v", err)
			}
			h.store = restarted
			h.engine = h.newEngine(p, restarted, nil)
			h.reconcile(t, p, s.to)
			if len(h.rec.seen) != 1 {
				t.Fatalf("restart repeated the action: %+v", h.rec.seen)
			}
			// Leaving the state and entering it again runs a new visit.
			h.reconcile(t, p, s.from)
			h.reconcile(t, p, s.to)
			if len(h.rec.seen) != 2 {
				t.Fatalf("re-entry did not run a new visit: %+v", h.rec.seen)
			}
			if got := h.journal(itemKey); len(got) != 1 {
				t.Fatalf("re-entry journal %+v, want the new visit's entry alone", got)
			}
		})
	}
}
