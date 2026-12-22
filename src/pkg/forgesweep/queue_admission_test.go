package forgesweep

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/effects"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/writeback"
)

// fakeAdmit is a scripted queue identity: the second, non-author write
// identity the admission pass applies labels through.
type fakeAdmit struct {
	self    string
	selfErr error
	addErr  error
	added   map[int][]string
}

func (f *fakeAdmit) AddLabels(_ context.Context, _ string, n int, labels []string) error {
	if f.addErr != nil {
		return f.addErr
	}
	if f.added == nil {
		f.added = map[int][]string{}
	}
	f.added[n] = append(f.added[n], labels...)
	return nil
}

func (f *fakeAdmit) CreateIssueComment(context.Context, string, int, string) error { return nil }

func (f *fakeAdmit) Self(context.Context) (string, error) { return f.self, f.selfErr }

// admitAPI is one change request (#7, head "abc") whose review verdict
// approves the head and whose CI is green: everything the pass needs. The
// PullFacts re-read the pass makes immediately before the label write sees
// the same head.
func admitAPI() *fakeAPI {
	return &fakeAPI{
		open: []forge.ChangeRequest{{
			Number:    7,
			Repo:      "widgets",
			State:     "open",
			Author:    "hive-bot",
			HeadSHA:   "abc",
			CreatedAt: time.Unix(1700000000, 0).UTC(),
		}},
		pulls:  map[int]forge.PullFacts{7: {Number: 7, State: "open", Author: "hive-bot", HeadSHA: "abc", Mergeable: true}},
		status: map[string][2]any{"abc": {"success", 2}},
		self:   "hive-bot",
	}
}

func admitSweeper(api *fakeAPI, admit *fakeAdmit) *Sweeper {
	s := sweeperFor(api)
	// The pass asks the verdict source in claim form (claimRepo: owner/name
	// once an Org is set), so accept the repo under any owner.
	s.ApprovedVerdict = func(repo string, number int, headSHA string) bool {
		name := strings.TrimPrefix(repo, "acme/")
		return name == "widgets" && number == 7 && headSHA == "abc"
	}
	s.AdmitAPI = func(string) (AdmitAPI, error) { return admit, nil }
	s.DCOLabel = "dco"
	return s
}

func TestAdmitApprovedAppliesLabelsThroughQueueIdentity(t *testing.T) {
	api := admitAPI()
	admit := &fakeAdmit{self: "hive-admin"}
	s := admitSweeper(api, admit)
	s.Org = "acme"
	b := &recordingBoundary{}
	s.Mutation = b
	got := s.AdmitApproved(context.Background())
	if len(got) != 1 || !got[0].Admitted || got[0].Reason != "" {
		t.Fatalf("AdmitApproved = %+v, want one admission", got)
	}
	if want := map[int][]string{7: {"lgtm", "dco"}}; !reflect.DeepEqual(admit.added, want) {
		t.Errorf("labels applied = %v, want %v", admit.added, want)
	}
	if len(b.claims) != 1 {
		t.Fatalf("claims = %+v, want one", b.claims)
	}
	c := b.claims[0]
	if c.Kind != effects.KindLabelMutation || c.Target != "7" || c.Repo != "acme/widgets" {
		t.Errorf("claim = %+v, want a label mutation on acme/widgets#7", c)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("claim failed Validate: %v", err)
	}
	if c.Inputs["labels"] != "lgtm,dco" || c.Inputs["head"] != "abc" {
		t.Errorf("claim inputs = %v, want labels=lgtm,dco head=abc", c.Inputs)
	}
}

// TestAdmitApprovedHeadPinsTheVerdict: the pass asks the verdict source for
// the change request's CURRENT head, so a push after a verdict leaves the new
// head unadmitted until it is reviewed again.
func TestAdmitApprovedHeadPinsTheVerdict(t *testing.T) {
	var asked [][3]any
	api := admitAPI()
	s := admitSweeper(api, &fakeAdmit{self: "hive-admin"})
	s.Org = "acme"
	s.ApprovedVerdict = func(repo string, number int, headSHA string) bool {
		asked = append(asked, [3]any{repo, number, headSHA})
		return false
	}
	got := s.AdmitApproved(context.Background())
	if len(got) != 1 || got[0].Admitted || got[0].Reason != "no-approve-verdict" {
		t.Fatalf("AdmitApproved = %+v, want a no-approve-verdict skip", got)
	}
	if len(asked) != 1 || asked[0][0] != "acme/widgets" || asked[0][1] != 7 || asked[0][2] != "abc" {
		t.Errorf("verdict asked for %+v, want acme/widgets 7 abc", asked)
	}
}

func TestAdmitApprovedGates(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*fakeAPI, *fakeAdmit, *Sweeper)
		reason string
	}{
		{"draft", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.open[0].Draft = true }, "draft"},
		{"closed", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.open[0].State = "closed" }, "not-open"},
		{"no head", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.open[0].HeadSHA = "" }, "no-head"},
		{
			// Already queued: the sweep's own admission judges the label's
			// adder; the pass must not re-date that judgment.
			"already queued", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.open[0].Labels = []string{"lgtm"} }, "already-queued",
		},
		{
			"blocked by label", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.open[0].Labels = []string{"hold"} },
			"blocked-by-label:hold",
		},
		{
			// The queue identity authored the change request: its label is a
			// self-approval the sweep would refuse.
			"admit identity is the author", func(_ *fakeAPI, ad *fakeAdmit, _ *Sweeper) { ad.self = "hive-bot" }, "admit-identity-is-author",
		},
		{
			"author is the contributor identity", func(a *fakeAPI, _ *fakeAdmit, s *Sweeper) {
				a.open[0].Author = "contributor-relay"
				s.ContributorLogins = []string{"contributor-relay"}
			}, "author-is-contributor-identity",
		},
		{
			"admit identity is the contributor identity", func(_ *fakeAPI, ad *fakeAdmit, s *Sweeper) {
				ad.self = "contributor-relay"
				s.ContributorLogins = []string{"contributor-relay"}
			}, "admit-identity-is-contributor-identity",
		},
		{"ci red", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.status["abc"] = [2]any{"failure", 2} }, "ci-failure"},
		{"ci pending", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.status["abc"] = [2]any{"pending", 1} }, "ci-pending"},
		{"no ci", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.status["abc"] = [2]any{"success", 0} }, "no-ci"},
		{"status read failed", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) { a.statusErr = errBoom }, "status-read-failed"},
		{
			// A push landed between the listing and the label write: the
			// head the verdict approved is no longer the pull request's
			// head, and the sweep's pushed-after-label refusal cannot see a
			// push that precedes the label, so the pass must refuse itself.
			"head moved before the write", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) {
				a.pulls[7] = forge.PullFacts{Number: 7, State: "open", Author: "hive-bot", HeadSHA: "def"}
			}, "head-moved",
		},
		{
			"head read failed", func(a *fakeAPI, _ *fakeAdmit, _ *Sweeper) {
				a.pullErr = map[int]error{7: errBoom}
			}, "head-read-failed",
		},
		{
			"writeback gate refused", func(_ *fakeAPI, _ *fakeAdmit, s *Sweeper) {
				s.Gate = func(string, writeback.Item, writeback.Kind, string) writeback.Decision {
					return writeback.Decision{Allowed: false, Reason: "level"}
				}
			}, "writeback:level",
		},
		{
			"boundary denied", func(_ *fakeAPI, _ *fakeAdmit, s *Sweeper) {
				b := &recordingBoundary{deny: true}
				s.Mutation = b
			}, "label-write-failed",
		},
		{
			"forge refused the label", func(_ *fakeAPI, ad *fakeAdmit, _ *Sweeper) {
				ad.addErr = errors.New("403")
			}, "label-write-failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := admitAPI()
			admit := &fakeAdmit{self: "hive-admin"}
			s := admitSweeper(api, admit)
			tc.mutate(api, admit, s)
			got := s.AdmitApproved(context.Background())
			if len(got) != 1 || got[0].Admitted || got[0].Reason != tc.reason {
				t.Fatalf("AdmitApproved = %+v, want one skip with reason %q", got, tc.reason)
			}
			if len(admit.added) != 0 {
				t.Errorf("labels applied = %v, want none", admit.added)
			}
		})
	}
}

// TestAdmitApprovedAsksTheWritebackGate: the label write is unsolicited on an
// item the hive did not open, so the gate decides under KindVerdictLabel and
// the item it sees carries the change request's own facts.
func TestAdmitApprovedAsksTheWritebackGate(t *testing.T) {
	api := admitAPI()
	api.open[0].Author = "someone"
	s := admitSweeper(api, &fakeAdmit{self: "hive-admin"})
	var asked []writeback.Item
	var kinds []writeback.Kind
	s.Gate = func(repo string, item writeback.Item, kind writeback.Kind, preview string) writeback.Decision {
		if repo != "widgets" || !strings.Contains(preview, "merge queue") {
			t.Errorf("gate asked repo=%q preview=%q", repo, preview)
		}
		asked = append(asked, item)
		kinds = append(kinds, kind)
		return writeback.Decision{Allowed: true, Reason: writeback.ReasonNoGate}
	}
	got := s.AdmitApproved(context.Background())
	if len(got) != 1 || !got[0].Admitted {
		t.Fatalf("AdmitApproved = %+v, want one admission", got)
	}
	if len(asked) != 1 {
		t.Fatalf("gate asked %d times, want once", len(asked))
	}
	if kinds[0] != writeback.KindVerdictLabel {
		t.Errorf("gate kind = %q, want %q", kinds[0], writeback.KindVerdictLabel)
	}
	it := asked[0]
	if it.Number != 7 || !it.IsPR || it.Author != "someone" || it.HiveAuthored || !it.CreatedAt.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Errorf("gate item = %+v", it)
	}
}

// TestAdmitApprovedMarksHiveAuthoredForTheGate: a change request authored by
// the sweep identity (the hive's own user) is the hive's own item, which the
// write-back gate never blocks.
func TestAdmitApprovedMarksHiveAuthoredForTheGate(t *testing.T) {
	api := admitAPI()
	s := admitSweeper(api, &fakeAdmit{self: "hive-admin"})
	var hiveAuthored []bool
	s.Gate = func(_ string, item writeback.Item, _ writeback.Kind, _ string) writeback.Decision {
		hiveAuthored = append(hiveAuthored, item.HiveAuthored)
		return writeback.Decision{Allowed: true}
	}
	if got := s.AdmitApproved(context.Background()); len(got) != 1 || !got[0].Admitted {
		t.Fatalf("AdmitApproved = %+v, want one admission", got)
	}
	if len(hiveAuthored) != 1 || !hiveAuthored[0] {
		t.Errorf("HiveAuthored = %v, want true for the sweep identity's own change request", hiveAuthored)
	}
}

// TestAdmitApprovedOffWithoutAQueueIdentity: no queue identity, no verdict
// source or no automerge label means no pass — a GitLab sweeper and an
// unconfigured Forgejo one are unchanged.
func TestAdmitApprovedOffWithoutAQueueIdentity(t *testing.T) {
	api := admitAPI()
	admit := &fakeAdmit{self: "hive-admin"}
	s := admitSweeper(api, admit)
	s.AdmitAPI = nil
	if got := s.AdmitApproved(context.Background()); got != nil {
		t.Errorf("AdmitApproved without AdmitAPI = %+v, want nil", got)
	}
	s = admitSweeper(api, admit)
	s.ApprovedVerdict = nil
	if got := s.AdmitApproved(context.Background()); got != nil {
		t.Errorf("AdmitApproved without ApprovedVerdict = %+v, want nil", got)
	}
	s = admitSweeper(api, admit)
	s.AutoMergeLabel = ""
	if got := s.AdmitApproved(context.Background()); got != nil {
		t.Errorf("AdmitApproved without an automerge label = %+v, want nil", got)
	}
	if len(admit.added) != 0 {
		t.Errorf("labels applied = %v, want none", admit.added)
	}
}

// TestAdmitApprovedSkipsRepoWhenTheQueueIdentityIsUnknown: without the queue
// identity's login the pass cannot tell its own change requests apart, so it
// admits nothing on that repo rather than risk a self-approval.
func TestAdmitApprovedSkipsRepoWhenTheQueueIdentityIsUnknown(t *testing.T) {
	api := admitAPI()
	admit := &fakeAdmit{selfErr: errBoom}
	s := admitSweeper(api, admit)
	if got := s.AdmitApproved(context.Background()); got != nil {
		t.Errorf("AdmitApproved = %+v, want no outcomes", got)
	}
	if len(admit.added) != 0 {
		t.Errorf("labels applied = %v, want none", admit.added)
	}
}

// TestAdmitApprovedAdmissionFeedsTheAutomergeSweep: a change request the
// pass labels on this tick is merged by the automerge pass that follows it
// on the same tick, as the wiring in cmd/hive orders them.
func TestAdmitApprovedAdmissionFeedsTheAutomergeSweep(t *testing.T) {
	api := admitAPI()
	admit := &fakeAdmit{self: "hive-admin"}
	s := admitSweeper(api, admit)
	if got := s.AdmitApproved(context.Background()); len(got) != 1 || !got[0].Admitted {
		t.Fatalf("AdmitApproved = %+v, want one admission", got)
	}
	// The automerge sweep reads the forge afresh: the labelled change
	// request, its label added by the queue identity (a non-author writer).
	api.open[0].Labels = []string{"lgtm", "dco"}
	api.pulls = map[int]forge.PullFacts{7: {Number: 7, State: "open", Mergeable: true, Author: "hive-bot", Labels: []string{"lgtm", "dco"}, HeadSHA: "abc"}}
	api.labeler = map[int]string{7: "hive-admin"}
	api.perms = map[string]string{"hive-admin": "admin"}
	merged := s.AutoMerge(context.Background())
	if len(merged) != 1 || !merged[0].Merged {
		t.Fatalf("AutoMerge after admission = %+v, want one merge", merged)
	}
}
