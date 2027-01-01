package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#23330: Adopt / Adopt now on a PR that edits workflow or
// action files is refused by the adoption engine on every pass, so the
// decision endpoint refuses it up front and the row stops offering it.

func TestRepoItemAdoptRefusedOnWorkflowPathPR(t *testing.T) {
	const head = "feedfacefeedfacefeedfacefeedfacefeedface"
	cases := []struct {
		name, file, body string
	}{
		{"adopt now", ".github/workflows/x.yml", `{"decision":"adopt","force":true,"type":"pr"}`},
		{"adopt", ".github/workflows/release.yml", `{"decision":"adopt","type":"pr"}`},
		{"action definition", ".github/actions/setup/action.yml", `{"decision":"adopt","force":true,"type":"pr"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := &repoItemDecisionMock{prForeign: true, prFiles: []string{"README.md", tc.file}}
			srv, store := takeoverServer(t, mock)
			nudged := false
			srv.deps.SweepNudge = func(string, int) { nudged = true }

			w := postRepoItemDecision(t, srv, 8, "writer", tc.body)
			out := decodeDecision(t, w.Body.String())
			if w.Code != http.StatusOK || out.Status != rowActionRefused || out.Status == repoItemDecisionStatusAdoptionQueued {
				t.Fatalf("code=%d out=%+v", w.Code, out)
			}
			res := out.Result
			if res == nil || res.Action != rowActionRefused || res.Why != adoptWorkflowRefusedReason ||
				!strings.Contains(res.Outcome, "workflow") || !strings.Contains(res.Next, "closes it as superseded") ||
				len(res.Options) != 1 || res.Options[0].Action != decisionActionCloseSuperseded {
				t.Fatalf("result = %+v", res)
			}
			if len(mock.comments) != 0 || len(mock.added) != 0 || nudged {
				t.Fatalf("refused adoption wrote: comments=%v added=%v nudged=%v", mock.comments, mock.added, nudged)
			}
			key := stagelabels.Key("testorg/testrepo", 8)
			if rec, _ := store.Get(key); recForced(rec) {
				t.Fatalf("refused Adopt now left a forced mark: %+v", rec)
			}
			if !srv.adoptWorkflowFence.fenced(key, head) {
				t.Fatal("refused head not remembered for the row")
			}
		})
	}
}

// A PR whose files leave the workflow directories alone is still queued,
// and a clean read forgets an earlier fenced head.
func TestRepoItemAdoptQueuedWithoutWorkflowPath(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prFiles: []string{"docs/workflows/x.yml", "src/.github-workflows.go"}}
	srv, _ := takeoverServer(t, mock)
	srv.deps.SweepNudge, srv.deps.WebhookWake = nil, nil
	key := stagelabels.Key("testorg/testrepo", 8)
	srv.adoptWorkflowFence.note(key, "feedfacefeedfacefeedfacefeedfacefeedface", true)

	w := postRepoItemDecision(t, srv, 8, "writer", `{"decision":"adopt","force":true,"type":"pr"}`)
	out := decodeDecision(t, w.Body.String())
	if w.Code != http.StatusOK || out.Status != repoItemDecisionStatusAdoptionQueued {
		t.Fatalf("code=%d out=%+v", w.Code, out)
	}
	if srv.adoptWorkflowFence.fenced(key, "feedfacefeedfacefeedfacefeedfacefeedface") {
		t.Fatal("clean read kept the fenced head")
	}
}

func TestStageTrackerTakeoverAdoptNowDisabledOnWorkflowPath(t *testing.T) {
	now := time.Date(2026, 10, 28, 16, 0, 0, 0, time.UTC)
	key := stagelabels.Key("hivecommons/hive", 14524)
	evidence := map[string]func(*Server, *stagelabels.Store){
		"files read by the decision endpoint": func(s *Server, _ *stagelabels.Store) {
			s.adoptWorkflowFence.note(key, "feed", true)
		},
		"engine refusal on record": func(_ *Server, store *stagelabels.Store) {
			store.MarkAdoptionEscalated(key, "feed", adoptWorkflowRefusedReason)
		},
		"diff fence on record": func(_ *Server, store *stagelabels.Store) {
			store.NoteAdoptDiffFence(key, "contributor-lane:workflow-path")
		},
	}
	for name, mark := range evidence {
		t.Run(name, func(t *testing.T) {
			s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyNever, offlinePresence(now.Add(-26*time.Hour)))
			s.rerouteCandidates = func(string) []RerouteCandidate { return []RerouteCandidate{{Login: "bee2", Capable: true}} }
			if tk := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524).Takeover; tk == nil || !tk.AdoptNow {
				t.Fatalf("precondition: Adopt now offered: %+v", tk)
			}
			mark(s, store)
			it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
			tk := it.Takeover
			if tk == nil || tk.AdoptNow || tk.AdoptNowReason != takeoverAdoptNowDisabledWorkflowPath || !tk.Reroute {
				t.Fatalf("takeover = %+v", tk)
			}
			d := it.DecisionNeeded
			if d == nil {
				t.Fatal("no decision popover")
			}
			adopt := decisionOptionByAction(t, d, decisionActionAdoptNow)
			if adopt.Enabled || adopt.ReasonIfDisabled != takeoverAdoptNowDisabledWorkflowPath || !strings.Contains(adopt.ReasonIfDisabled, "closes it as superseded") {
				t.Fatalf("adopt now option = %+v", adopt)
			}
		})
	}
}

// Under maintainer_policy ask the lead Adopt is disabled the same way.
func TestStageTrackerAdoptionAskAdoptDisabledOnWorkflowPath(t *testing.T) {
	now := time.Date(2026, 10, 28, 16, 0, 0, 0, time.UTC)
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, offlinePresence(now.Add(-26*time.Hour)))
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now.Add(-25*time.Hour))
	s.adoptWorkflowFence.note(key, "feed", true)
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if it.DecisionNeeded == nil {
		t.Fatal("no decision popover")
	}
	adopt := decisionOptionByAction(t, it.DecisionNeeded, decisionActionAdopt)
	if adopt.Enabled || adopt.ReasonIfDisabled != takeoverAdoptNowDisabledWorkflowPath {
		t.Fatalf("adopt option = %+v", adopt)
	}
}
