package dashboard

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
)

// The owner's rule (hivecommons/hive#28793): "Let hive decide" is the hive's
// own rules deciding. The adjudicator only informs. What the click does, and
// what a person's Approve does, is the same with no recommendation, with one
// that agrees and with one that disagrees. If this test fails, the adjudicator
// has started to change what a click does: that needs the owner's word first.
func TestLetHiveDecideIgnoresTheAdjudicator(t *testing.T) {
	const repo = "testorg/testrepo"
	pinDelegatedClock(t, "2026-12-30T12:00:00Z")
	// What differs between two runs of the same click: job ids and times.
	volatile := regexp.MustCompile(`@[0-9a-z]{8,}|\d{4}-\d\d-\d\dT[0-9:.]+(Z|[+-]\d\d:\d\d)`)
	recommend := func(what adjudication.Recommendation, itemType, id string) *adjudication.Record {
		return &adjudication.Record{Repo: repo, ID: id, Type: itemType, Recommendation: what, Reason: "x", Note: "x", Revision: "aaa", By: "adjudicator", At: time.Now()}
	}
	for _, item := range []struct {
		name, kind, itemType, id string
		number                   int
	}{
		{"change", "pr", adjudication.TypeChange, "8", 8},
		{"issue", "issue", adjudication.TypeIssue, "7", 7},
	} {
		click := map[string]func(*testing.T, *Server) (int, string){
			"let hive decide": func(t *testing.T, s *Server) (int, string) {
				w := postDelegated(t, s, item.number, "writer", `{"type":"`+item.kind+`"}`, nil)
				return w.Code, w.Body.String()
			},
			"approve": func(t *testing.T, s *Server) (int, string) {
				w := postRepoItemDecision(t, s, item.number, "writer", `{"type":"`+item.kind+`","decision":"approve"}`)
				return w.Code, w.Body.String()
			},
		}
		for name, press := range click {
			t.Run(item.name+"/"+name, func(t *testing.T) {
				outcome := func(rec *adjudication.Record) string {
					mock := &repoItemDecisionMock{issueLabels: []string{"stage/045-needs-decision", "needs-human"}}
					s := newDelegatedServer(t, mock)
					s.operatorActionStore = newOperatorActionStore("")
					if rec != nil {
						if !s.clankerLaneClaims().recordRecommendation(*rec) {
							t.Fatal("the recommendation was not stored")
						}
						// The row shows it too, as it does on the board.
						s.stageTrackerCacheMu.Lock()
						for i := range s.stageTrackerCache.items {
							if it := &s.stageTrackerCache.items[i]; it.Number == item.number {
								it.Recommendation = rec
							}
						}
						s.stageTrackerCacheMu.Unlock()
					}
					code, body := press(t, s)
					if code != http.StatusOK {
						t.Fatalf("the click answered %d %s, so it pins nothing", code, body)
					}
					var actions []string
					for _, a := range s.operatorActions().List(repo, item.number) {
						actions = append(actions, strings.Join([]string{a.Action, a.Outcome, a.Detail, a.Verdict, a.Rule}, "|"))
					}
					added := slices.Clone(mock.added)
					slices.Sort(added)
					wrote, err := json.Marshal(map[string]any{"code": code, "body": body, "comments": mock.comments, "added": added,
						"removed": mock.removed, "edits": mock.edits, "reviews": mock.reviews, "merges": mock.merges, "actions": actions})
					if err != nil {
						t.Fatal(err)
					}
					if len(mock.comments) == 0 {
						t.Fatalf("the click wrote nothing, so it pins nothing: %s", wrote)
					}
					return volatile.ReplaceAllString(string(wrote), "~")
				}
				want := outcome(nil)
				for _, what := range adjudication.Recommendations {
					if got := outcome(recommend(what, item.itemType, item.id)); got != want {
						t.Errorf("with the adjudicator recommending %q the click does something else\n got %s\nwant %s", what, got, want)
					}
				}
			})
		}
	}
}
