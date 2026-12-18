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
	"github.com/hivecommons/hive/pkg/writeback"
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

// TestClearExecutedDecisionNeedsHumanNotContentDeduped: the gated removal
// must not go through the content dedupe layer. A transient RemoveLabel
// failure is retried on the next poll, and a second PR cleared right after
// the first is not burst-held.
func TestClearExecutedDecisionNeedsHumanNotContentDeduped(t *testing.T) {
	failNext := map[int]bool{11: true}
	removes := map[int]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var number int
		var rest string
		if _, err := fmt.Sscanf(r.URL.Path, "/repos/o/r/issues/%d/%s", &number, &rest); err == nil {
			switch rest {
			case "timeline":
				json.NewEncoder(w).Encode([]map[string]any{
					{"event": "labeled", "label": map[string]string{"name": "needs-human"}, "actor": map[string]string{"login": testHiveAppBotLogin, "type": "Bot"}, "created_at": "2026-12-07T07:00:00Z"},
				})
			case "comments":
				fmt.Fprint(w, "[]")
			case "labels/needs-human":
				if failNext[number] {
					failNext[number] = false
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				removes[number]++
				fmt.Fprint(w, "[]")
			default:
				t.Errorf("unexpected request: %s", r.URL)
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		if r.URL.Path == "/repos/o/r/commits/newhead/check-suites" {
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_suites": []map[string]any{{"id": 1, "created_at": "2026-12-07T14:58:10Z"}}})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/11" {
			// The 502 removal is settled by reading the labels back
			// (hivecommons/hive#22817): needs-human is still on the PR.
			json.NewEncoder(w).Encode(map[string]any{"number": 11, "labels": []map[string]string{{"name": "needs-human"}}})
			return
		}
		t.Errorf("unexpected request: %s", r.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "o/r", nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.SetAppBotLogin(testHiveAppBotLogin)
	c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"o/r": {Mode: writeback.RepoModeFull}}}, writeback.Deps{}, ""))
	c.SetOtherNeedsHumanReason(func(string, int) bool { return false })
	c.SetHeadApproved(func(repo string, _ int, head string) bool { return repo == "o/r" && head == "newhead" })
	clear := func(number int) bool {
		pr := &gh.PullRequest{Number: gh.Ptr(number), Head: &gh.PullRequestBranch{SHA: gh.Ptr("newhead")}}
		return !hasExactLabel(c.clearExecutedDecisionNeedsHuman(context.Background(), "o/r", pr, []string{"needs-human"}), "needs-human")
	}
	if clear(11) {
		t.Fatal("cleared despite RemoveLabel failure")
	}
	if !clear(11) {
		t.Fatal("retry after transient RemoveLabel failure was suppressed")
	}
	if !clear(12) {
		t.Fatal("second PR cleared inside the burst window was held")
	}
	if removes[11] != 1 || removes[12] != 1 {
		t.Fatalf("removes = %v, want one per PR", removes)
	}
}
