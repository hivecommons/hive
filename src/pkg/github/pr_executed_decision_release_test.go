package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/escalation"
)

// TestClearExecutedDecisionNeedsHuman covers hivecommons/hive#22012: a
// `needs-human` the hive applied comes off once the head moved after it and
// the swarm approves the new head; a person's `needs-human` is never touched.
func TestClearExecutedDecisionNeedsHuman(t *testing.T) {
	for _, tc := range []struct {
		name                                                       string
		personApplied, sameHead, notApproved, escalated, trustNote bool
		decisionLabel, noVerdictCheck, eventsFail, commitFail      bool
		handOffNote, noSuites                                      bool
		wantClear                                                  bool
	}{
		{name: "hive park, decision executed on new head", wantClear: true},
		{name: "person-applied needs-human is untouched", personApplied: true},
		{name: "head did not move after the park", sameHead: true},
		{name: "new head not approved", notApproved: true},
		{name: "fix-loop ledger hand-off", escalated: true},
		{name: "reporter-trust park", trustNote: true},
		{name: "decision park also present", decisionLabel: true},
		{name: "no verdict lookup fails closed", noVerdictCheck: true},
		{name: "timeline unavailable", eventsFail: true},
		{name: "check suites unavailable", commitFail: true},
		{name: "head with no check suite fails closed", noSuites: true},
		{name: "dashboard send-to-human hand-off", handOffNote: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			removes := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/o/r/issues/11/timeline":
					if tc.eventsFail {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					actor, kind := testHiveAppBotLogin, "Bot"
					if tc.personApplied {
						actor, kind = "maintainer", "User"
					}
					json.NewEncoder(w).Encode([]map[string]any{
						{"event": "labeled", "label": map[string]string{"name": "needs-human"}, "actor": map[string]string{"login": testHiveAppBotLogin, "type": "Bot"}, "created_at": "2026-12-07T06:00:00Z"},
						{"event": "unlabeled", "label": map[string]string{"name": "needs-human"}, "actor": map[string]string{"login": testHiveAppBotLogin, "type": "Bot"}, "created_at": "2026-12-07T06:30:00Z"},
						{"event": "labeled", "label": map[string]string{"name": "needs-human"}, "actor": map[string]string{"login": actor, "type": kind}, "created_at": "2026-12-07T07:00:00Z"},
					})
				case "/repos/o/r/commits/newhead/check-suites":
					if tc.commitFail {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					suites := []map[string]any{
						{"id": 1, "created_at": "2026-12-07T14:58:10Z"},
						{"id": 2, "created_at": "2026-12-07T14:57:59Z"},
					}
					if tc.sameHead {
						// One suite after the park must not hide the push before it.
						suites = append(suites, map[string]any{"id": 3, "created_at": "2026-12-07T06:58:40Z"})
					}
					if tc.noSuites {
						suites = nil
					}
					json.NewEncoder(w).Encode(map[string]any{"total_count": len(suites), "check_suites": suites})
				case "/repos/o/r/issues/11/comments":
					comments := []map[string]any{}
					if tc.trustNote {
						comments = append(comments, map[string]any{"body": ReporterTrustNoticeMarker, "created_at": "2026-12-07T07:00:01Z", "user": map[string]string{"login": testHiveAppBotLogin}})
					}
					if tc.handOffNote {
						comments = append(comments, map[string]any{"body": ReviewLoopHandOffMarker + "\n## Sent to a human", "created_at": "2026-12-07T07:00:01Z", "user": map[string]string{"login": testHiveAppBotLogin}})
					}
					json.NewEncoder(w).Encode(comments)
				case "/repos/o/r/issues/11/labels/needs-human":
					if r.Method != http.MethodDelete {
						t.Errorf("method = %s", r.Method)
					}
					removes++
					fmt.Fprint(w, "[]")
				default:
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := NewClientForTest(srv.URL, "o/r", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			c.SetAppBotLogin(testHiveAppBotLogin)
			store := escalation.Load(filepath.Join(t.TempDir(), "ledger.json"))
			if tc.escalated {
				store.ObserveRed([]escalation.Observation{{Repo: "o/r", Number: 11, HeadSHA: "red", Red: true}})
				store.MarkEscalated("o/r", 11)
			}
			c.SetOtherNeedsHumanReason(store.IsEscalated)
			if !tc.noVerdictCheck {
				c.SetHeadApproved(func(repo string, number int, head string) bool {
					return !tc.notApproved && repo == "o/r" && number == 11 && head == "newhead"
				})
			}
			labels := []string{"needs-human", "bug"}
			if tc.decisionLabel {
				labels = append(labels, NeedsDecisionStageLabel)
			}
			pr := &gh.PullRequest{Number: gh.Ptr(11), Head: &gh.PullRequestBranch{SHA: gh.Ptr("newhead")}}
			got := c.clearExecutedDecisionNeedsHuman(context.Background(), "o/r", pr, labels)
			if cleared := !hasExactLabel(got, "needs-human"); cleared != tc.wantClear {
				t.Fatalf("labels = %v, want clear %v", got, tc.wantClear)
			}
			if !hasExactLabel(got, "bug") {
				t.Fatal("unrelated label removed")
			}
			wantRemoves := 0
			if tc.wantClear {
				wantRemoves = 1
			}
			if removes != wantRemoves {
				t.Fatalf("removes = %d, want %d", removes, wantRemoves)
			}
		})
	}
}
