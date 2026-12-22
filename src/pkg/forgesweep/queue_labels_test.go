package forgesweep

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/writeback"
)

// queueReadyAPI is one change request (#66) whose recorded verdict approves
// its head: the shape the queue pass exists to release
// (hivecommons/hive#25939). The hive's service identity (hive-admin, an
// admin on the repo) is not the author.
func queueReadyAPI() *fakeAPI {
	return &fakeAPI{
		self: "hive-admin",
		open: []forge.ChangeRequest{{Number: 66, Author: "contributor-relay"}},
		pulls: map[int]forge.PullFacts{66: {
			Number: 66, State: "open", Mergeable: true, Author: "contributor-relay",
			Labels: []string{"kind/bug"}, HeadSHA: "abc",
		}},
		perms:   map[string]string{"hive-admin": "admin"},
		status:  map[string][2]any{"abc": {"success", 2}},
		commits: map[int][]forge.PullCommit{66: {{Message: "fix the widget\n\nSigned-off-by: Dev <dev@example.com>"}}},
	}
}

func queueSweeper(api *fakeAPI) *Sweeper {
	return &Sweeper{
		Repos:            []string{"widgets"},
		API:              func(string) (forge.SweepAPI, error) { return api, nil },
		AutoMergeEnabled: func(string) bool { return true },
		AutoMergeLabel:   "automerge",
		BlockingLabels:   []string{"hold"},
		Verdict: func(repo string, number int, head string) (QueueVerdict, bool) {
			if number != 66 || head != "abc" {
				return QueueVerdict{}, false
			}
			return QueueVerdict{Approved: true, Verdict: "approve", HeadSHA: "abc"}, true
		},
	}
}

func TestQueueApprovedQueuesApprovedGreenChangeRequest(t *testing.T) {
	api := queueReadyAPI()
	got := queueSweeper(api).QueueApproved(context.Background())
	if len(got) != 1 || !got[0].Queued || got[0].Reason != "" {
		t.Fatalf("QueueApproved = %+v, want one queued outcome", got)
	}
	if want := []string{"dco", "automerge"}; !reflect.DeepEqual(got[0].Labels, want) {
		t.Errorf("labels = %v, want %v", got[0].Labels, want)
	}
	if !reflect.DeepEqual(api.added[66], []string{"dco", "automerge"}) {
		t.Errorf("applied = %v, want dco and automerge", api.added[66])
	}
}

// TestQueueApprovedPassesTheSweepAdmission is the end-to-end shape from the
// issue: after the queue pass labels an approved change request, the
// automerge sweep of the same pass merges it, because the hive's service
// identity is a non-author writer whose label no push followed.
func TestQueueApprovedPassesTheSweepAdmission(t *testing.T) {
	api := queueReadyAPI()
	api.labeler = map[int]string{66: "hive-admin"}
	s := queueSweeper(api)
	s.QueueApproved(context.Background())
	merges := s.AutoMerge(context.Background())
	if len(merges) != 1 || !merges[0].Merged {
		t.Fatalf("AutoMerge after queueing = %+v, want one merge", merges)
	}
	if len(api.merges) != 1 || api.merges[0].HeadSHA != "abc" {
		t.Errorf("merges = %+v", api.merges)
	}
}

// TestQueueApprovedSkips is the pass's refusal table: every row is a change
// request the pass must leave unlabelled.
func TestQueueApprovedSkips(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*fakeAPI, *Sweeper)
		reason string
	}{
		{"closed", func(api *fakeAPI, s *Sweeper) {
			p := api.pulls[66]
			p.State = "closed"
			api.pulls[66] = p
		}, "not-open"},
		{"draft on the fresh read", func(api *fakeAPI, s *Sweeper) {
			p := api.pulls[66]
			p.Draft = true
			api.pulls[66] = p
		}, "draft"},
		{"held", func(api *fakeAPI, s *Sweeper) {
			p := api.pulls[66]
			p.Labels = append(p.Labels, "hold")
			api.pulls[66] = p
		}, "blocked-by-label:hold"},
		{"self-authored", func(api *fakeAPI, s *Sweeper) {
			p := api.pulls[66]
			p.Author = "hive-admin"
			api.pulls[66] = p
		}, "self-authored"},
		{"verdict without a head", func(api *fakeAPI, s *Sweeper) {
			s.Verdict = func(string, int, string) (QueueVerdict, bool) {
				return QueueVerdict{Approved: true, Verdict: "approve"}, true
			}
		}, "verdict-no-head"},
		{"no verdict", func(api *fakeAPI, s *Sweeper) {
			s.Verdict = func(string, int, string) (QueueVerdict, bool) { return QueueVerdict{}, false }
		}, "no-verdict"},
		{"stale verdict head", func(api *fakeAPI, s *Sweeper) {
			s.Verdict = func(string, int, string) (QueueVerdict, bool) {
				return QueueVerdict{Approved: true, Verdict: "approve", HeadSHA: "older"}, true
			}
		}, "stale-verdict-head"},
		{"withheld verdict", func(api *fakeAPI, s *Sweeper) {
			s.Verdict = func(string, int, string) (QueueVerdict, bool) {
				return QueueVerdict{Verdict: "changes_requested", HeadSHA: "abc"}, true
			}
		}, "verdict:changes_requested"},
		{"not mergeable", func(api *fakeAPI, s *Sweeper) {
			p := api.pulls[66]
			p.Mergeable = false
			api.pulls[66] = p
		}, "not-mergeable"},
		{"red ci", func(api *fakeAPI, s *Sweeper) {
			api.status["abc"] = [2]any{"failure", 2}
		}, "ci-failure"},
		{"no ci", func(api *fakeAPI, s *Sweeper) {
			api.status["abc"] = [2]any{"", 0}
		}, "no-ci"},
		{"no-dco label", func(api *fakeAPI, s *Sweeper) {
			p := api.pulls[66]
			p.Labels = append(p.Labels, "no-dco")
			api.pulls[66] = p
		}, "no-dco"},
		{"unsigned commit", func(api *fakeAPI, s *Sweeper) {
			api.commits[66] = []forge.PullCommit{{Message: "fix the widget"}}
		}, "dco-unsigned"},
		{"no commits", func(api *fakeAPI, s *Sweeper) {
			api.commits[66] = nil
		}, "dco-unsigned"},
		{"commits unreadable", func(api *fakeAPI, s *Sweeper) {
			api.commitErr = errBoom
		}, "commits-read-failed"},
		{"label write failed", func(api *fakeAPI, s *Sweeper) {
			api.addErr = errBoom
		}, "label-failed"},
		{"writeback refused", func(api *fakeAPI, s *Sweeper) {
			s.Gate = func(string, writeback.Item, writeback.Kind, string) writeback.Decision {
				return writeback.Decision{Reason: "level"}
			}
		}, "writeback:level"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := queueReadyAPI()
			s := queueSweeper(api)
			tc.mutate(api, s)
			got := s.QueueApproved(context.Background())
			if len(got) != 1 || got[0].Queued || got[0].Reason != tc.reason {
				t.Fatalf("QueueApproved = %+v, want one skipped outcome %q", got, tc.reason)
			}
			if len(api.added[66]) != 0 {
				t.Errorf("labels applied = %v, want none", api.added[66])
			}
		})
	}
}

// TestQueueApprovedPrefiltersDraftAndQueued pins the loop's cheap pre-filter:
// a draft or an already-queued change request in the list payload costs no
// fresh read and produces no outcome at all.
func TestQueueApprovedPrefiltersDraftAndQueued(t *testing.T) {
	for name, labels := range map[string][]string{"draft": nil, "queued": {"automerge"}} {
		api := queueReadyAPI()
		api.open[0].Draft = name == "draft"
		api.open[0].Labels = labels
		if got := queueSweeper(api).QueueApproved(context.Background()); got != nil {
			t.Errorf("%s: QueueApproved = %+v, want no outcomes", name, got)
		}
		if len(api.added[66]) != 0 {
			t.Errorf("%s: labels applied = %v, want none", name, api.added[66])
		}
	}
}

// TestQueueApprovedMergeCommitIsSkippedByDCO pins the trailer rule's merge
// exception: a merge commit among the change request's commits is not a DCO
// failure, exactly as the DCO App and Prow's plugin skip it.
func TestQueueApprovedMergeCommitIsSkippedByDCO(t *testing.T) {
	api := queueReadyAPI()
	api.commits[66] = []forge.PullCommit{
		{Message: "merge main into feat"},
		{Message: "fix the widget\n\nSigned-off-by: Dev <dev@example.com>"},
	}
	api.commits[66][0].Parents = 2
	got := queueSweeper(api).QueueApproved(context.Background())
	if len(got) != 1 || !got[0].Queued {
		t.Fatalf("QueueApproved = %+v, want the merge commit skipped", got)
	}
}

// TestQueueApprovedExistingDCOLabelAppliesOnlyTheQueueLabel keeps the pass
// from re-applying a `dco` label someone else already put on: its write is
// the missing automerge label only.
func TestQueueApprovedExistingDCOLabelAppliesOnlyTheQueueLabel(t *testing.T) {
	api := queueReadyAPI()
	p := api.pulls[66]
	p.Labels = append(p.Labels, "dco")
	api.pulls[66] = p
	got := queueSweeper(api).QueueApproved(context.Background())
	if len(got) != 1 || !got[0].Queued {
		t.Fatalf("QueueApproved = %+v, want one queued outcome", got)
	}
	if !reflect.DeepEqual(got[0].Labels, []string{"automerge"}) || !reflect.DeepEqual(api.added[66], []string{"automerge"}) {
		t.Errorf("labels = %v applied %v, want only automerge", got[0].Labels, api.added[66])
	}
}

// TestQueueApprovedRepoRefusals covers the per-repo refusals: no verdict
// resolver at all (GitLab's wiring), an adapter that cannot read commits, a
// hive login that is a shared contributor identity, and one without write.
func TestQueueApprovedRepoRefusals(t *testing.T) {
	// No resolver: the pass is off entirely.
	api := queueReadyAPI()
	s := queueSweeper(api)
	s.Verdict = nil
	if got := s.QueueApproved(context.Background()); got != nil {
		t.Errorf("no resolver: QueueApproved = %+v, want nil", got)
	}
	// An adapter without the commit read cannot derive a DCO verdict.
	noCommits := queueReadyAPI()
	bare := struct{ forge.SweepAPI }{noCommits}
	s2 := queueSweeper(noCommits)
	s2.API = func(string) (forge.SweepAPI, error) { return bare, nil }
	if got := s2.QueueApproved(context.Background()); got != nil {
		t.Errorf("no commit reader: QueueApproved = %+v, want nil", got)
	}
	// The hive's own login is a shared contributor identity.
	relay := queueReadyAPI()
	s3 := queueSweeper(relay)
	s3.ContributorLogins = []string{"hive-admin"}
	if got := s3.QueueApproved(context.Background()); got != nil {
		t.Errorf("contributor login: QueueApproved = %+v, want nil", got)
	}
	// The hive's own user lacks write: its label would never release.
	readOnly := queueReadyAPI()
	readOnly.perms["hive-admin"] = "read"
	if got := queueSweeper(readOnly).QueueApproved(context.Background()); got != nil {
		t.Errorf("read-only hive user: QueueApproved = %+v, want nil", got)
	}
}

// TestQueueApprovedAsksTheWritebackGate checks the item the gate decides on:
// the change request's own facts, under the self-satisfy-approval kind.
func TestQueueApprovedAsksTheWritebackGate(t *testing.T) {
	api := queueReadyAPI()
	s := queueSweeper(api)
	var asked []writeback.Item
	var kinds []writeback.Kind
	s.Gate = func(repo string, item writeback.Item, kind writeback.Kind, preview string) writeback.Decision {
		if repo != "widgets" || !strings.Contains(preview, "#66") || !strings.Contains(preview, "automerge") {
			t.Errorf("gate asked repo=%q preview=%q", repo, preview)
		}
		asked = append(asked, item)
		kinds = append(kinds, kind)
		return writeback.Decision{Allowed: true, Reason: "own-item"}
	}
	got := s.QueueApproved(context.Background())
	if len(got) != 1 || !got[0].Queued {
		t.Fatalf("QueueApproved = %+v, want one queued outcome", got)
	}
	if len(asked) != 1 || asked[0].Number != 66 || asked[0].Author != "contributor-relay" || !asked[0].IsPR || asked[0].HiveAuthored {
		t.Errorf("items = %+v", asked)
	}
	if len(kinds) != 1 || kinds[0] != writeback.KindSelfSatisfyApproval {
		t.Errorf("kinds = %v", kinds)
	}
}

// TestQueueApprovedWritesThroughTheMutationBoundary pins the label write's
// claim: owner/name repo, a label mutation on the change request, naming the
// labels it applies.
func TestQueueApprovedWritesThroughTheMutationBoundary(t *testing.T) {
	api := queueReadyAPI()
	s := queueSweeper(api)
	s.Org = "acme"
	b := &recordingBoundary{}
	s.Mutation = b
	if got := s.QueueApproved(context.Background()); len(got) != 1 || !got[0].Queued {
		t.Fatalf("QueueApproved = %+v, want one queued outcome", got)
	}
	if len(b.claims) != 1 {
		t.Fatalf("claims = %+v, want one", b.claims)
	}
	c := b.claims[0]
	if c.Repo != "acme/widgets" || c.Kind != effects.KindLabelMutation || c.Target != "66" || c.Inputs["labels"] != "dco,automerge" {
		t.Errorf("claim = %+v", c)
	}
}

// TestCommitsSignedOff is the pure trailer rule: an empty list is a gap, a
// merge commit is skipped, every other commit must carry a trailer.
func TestCommitsSignedOff(t *testing.T) {
	signed := forge.PullCommit{Message: "x\n\nSigned-off-by: A <a@example.com>"}
	unsigned := forge.PullCommit{Message: "x"}
	merge := forge.PullCommit{Message: "x", Parents: 2}
	if commitsSignedOff(nil) {
		t.Error("no commits: want refused")
	}
	if !commitsSignedOff([]forge.PullCommit{signed}) {
		t.Error("one signed commit: want signed off")
	}
	if commitsSignedOff([]forge.PullCommit{signed, unsigned}) {
		t.Error("an unsigned commit: want refused")
	}
	if !commitsSignedOff([]forge.PullCommit{signed, merge}) {
		t.Error("a merge commit: want skipped")
	}
	if commitsSignedOff([]forge.PullCommit{unsigned, merge}) {
		t.Error("an unsigned commit beside a merge: want refused")
	}
}

// TestQueueApprovedObserveAppliedReplaysAfterLabelRemoval pins the claim's
// ObserveApplied closure, the only path that re-queues a change request after
// a person removed the labels (#12512): it reports Applied only while every
// label the claim wrote is still on the change request.
func TestQueueApprovedObserveAppliedReplaysAfterLabelRemoval(t *testing.T) {
	api := queueReadyAPI()
	s := queueSweeper(api)
	b := &recordingBoundary{}
	s.Mutation = b
	if got := s.QueueApproved(context.Background()); len(got) != 1 || !got[0].Queued {
		t.Fatalf("QueueApproved = %+v, want one queued outcome", got)
	}
	observe := b.claims[0].ObserveApplied
	if observe == nil {
		t.Fatal("claim has no ObserveApplied")
	}
	st, err := observe(context.Background())
	if err != nil || !st.Applied {
		t.Fatalf("labels present: state=%+v err=%v, want Applied", st, err)
	}
	pf := api.pulls[66]
	pf.Labels = []string{"kind/bug", "dco"} // a person removed automerge
	api.pulls[66] = pf
	st, err = observe(context.Background())
	if err != nil || st.Applied {
		t.Fatalf("label removed: state=%+v err=%v, want not Applied so the write replays", st, err)
	}
}

// TestQueueApprovedRefusesAHeadThatMovedBeforeTheWrite pins the re-read inside
// the label write: a push between the verdict read and the write must not be
// labelled, or the label would postdate the push and approve unreviewed code.
func TestQueueApprovedRefusesAHeadThatMovedBeforeTheWrite(t *testing.T) {
	api := queueReadyAPI()
	s := queueSweeper(api)
	s.Mutation = &movingHeadBoundary{api: api}
	got := s.QueueApproved(context.Background())
	if len(got) != 1 || got[0].Queued || got[0].Reason != "head-moved" {
		t.Fatalf("QueueApproved = %+v, want one head-moved skip", got)
	}
	if len(api.added[66]) != 0 {
		t.Errorf("labels written for a moved head: %v", api.added[66])
	}
}

// movingHeadBoundary pushes a new head just before the write effect runs.
type movingHeadBoundary struct{ api *fakeAPI }

func (b *movingHeadBoundary) Execute(ctx context.Context, _ effects.Claim, effect func(context.Context) (effects.Result, error)) (effects.Result, error) {
	pf := b.api.pulls[66]
	pf.HeadSHA = "def"
	b.api.pulls[66] = pf
	return effect(ctx)
}
