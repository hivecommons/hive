package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

type hardSuppressFixture struct {
	number   int
	label    string
	body     string
	events   []map[string]any
	comments []wireComment
	timeline []map[string]any
	targets  map[string]string // GitHub API path to blocker response
	// blockedBy is the native "blocked by" dependency payload; nil serves [].
	blockedBy []map[string]any
	// aiAuthor is HardSuppressReconcileConfig.AIAuthor.
	aiAuthor string
}

func blocker(number int, state string) map[string]any {
	return map[string]any{
		"number": number, "state": state,
		"html_url":       fmt.Sprintf("https://github.com/testorg/console/issues/%d", number),
		"repository_url": "https://api.github.com/repos/testorg/console",
	}
}

func labelEvent(kind, actor, at, label string) map[string]any {
	return map[string]any{
		"event": kind, "created_at": at,
		"actor": map[string]string{"login": actor},
		"label": map[string]string{"name": label},
	}
}

// crossRefMergedPR is a cross-reference from an App-authored PR in the
// configured repo.
func crossRefMergedPR(number int, mergedAt string) map[string]any {
	return crossRefMergedPRBy(number, mergedAt, testHiveAppBotLogin, "testorg/console")
}

func crossRefMergedPRBy(number int, mergedAt, author, repoFullName string) map[string]any {
	pr := map[string]any{"url": "https://api.github.com/repos/" + repoFullName + "/pulls/" + fmt.Sprint(number)}
	if mergedAt != "" {
		pr["merged_at"] = mergedAt
	}
	return map[string]any{
		"event":      "cross-referenced",
		"created_at": "2026-10-14T19:00:00Z",
		"source": map[string]any{
			"type": "issue",
			"issue": map[string]any{
				"number":       number,
				"pull_request": pr,
				"user":         map[string]any{"login": author},
				"repository":   map[string]any{"full_name": repoFullName},
			},
		},
	}
}

func runHardSuppressFixture(t *testing.T, appBot string, fx hardSuppressFixture) (*HardSuppressReconcileResult, []string, []string) {
	t.Helper()
	org, repo := "testorg", "console"
	var mu sync.Mutex
	var removed, posted []string
	mux := http.NewServeMux()
	for path, payload := range fx.targets {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(payload))
		})
	}
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("labels") != fx.label {
			w.Write([]byte(`[]`))
			return
		}
		w.Write(mustMarshal(t, []wireIssue{{Number: fx.number, Title: "parked", Body: fx.body, CreatedAt: "2026-10-14T17:00:00Z", User: wireUser{"maintainer"}, Labels: []wireLabel{{Name: fx.label}}}}))
	})
	base := fmt.Sprintf("/repos/%s/%s/issues/%d", org, repo, fx.number)
	mux.HandleFunc(base+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, fx.events))
	})
	mux.HandleFunc(base+"/timeline", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, fx.timeline))
	})
	mux.HandleFunc(base+"/dependencies/blocked_by", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if fx.blockedBy == nil {
			w.Write([]byte(`[]`))
			return
		}
		w.Write(mustMarshal(t, fx.blockedBy))
	})
	mux.HandleFunc(base+"/comments", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			mu.Lock()
			posted = append(posted, "comment")
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":1}`))
			return
		}
		w.Write(mustMarshal(t, fx.comments))
	})
	mux.HandleFunc(base+"/labels/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			removed = append(removed, strings.TrimPrefix(r.URL.Path, base+"/labels/"))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[]`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, org, []string{repo})
	c.SetAppBotLogin(appBot)
	res, err := c.ReconcileHiveHardSuppress(context.Background(), HardSuppressReconcileConfig{Repos: []string{repo}, AIAuthor: fx.aiAuthor})
	if err != nil {
		t.Fatalf("ReconcileHiveHardSuppress: %v", err)
	}
	return res, removed, posted
}

func TestReconcileHiveHardSuppress(t *testing.T) {
	shaNotice := wireComment{User: wireUser{testHiveAppBotLogin}, Body: shaHoldComment, CreatedAt: "2026-10-13T12:00:01Z"}
	cases := []struct {
		name        string
		appBot      string
		fx          hardSuppressFixture
		wantRemoved []string
		wantLifted  int
	}{
		{
			name:   "sha hold lifted after referencing PR merged (#11732)",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 11732, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-13T12:00:00Z", "hold")},
				comments: []wireComment{shaNotice},
				timeline: []map[string]any{crossRefMergedPR(11736, "2026-10-14T20:00:00Z")},
			},
			wantRemoved: []string{"hold"},
			wantLifted:  1,
		},
		{
			name:   "app-applied blocked lifted after PRs merged since (#11854)",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 11854, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPR(11990, "2026-10-15T01:00:00Z")},
			},
			wantRemoved: []string{"blocked"},
			wantLifted:  1,
		},
		{
			name:   "merged referencing PR cannot lift an open named blocker",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:    []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				comments:  []wireComment{{Body: "<!-- hive:blocked-on pr=o/r#2 -->"}},
				targets:   map[string]string{"/repos/o/r/pulls/2": `{"number":2,"state":"open"}`},
				timeline:  []map[string]any{crossRefMergedPR(3, "2026-10-15T01:00:00Z")},
				blockedBy: []map[string]any{blocker(4, "closed")},
			},
		},
		{
			name:   "newest marker's merged PR lifts without a cross-reference",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked", body: "<!-- hive:blocked-on issue=o/r#5 -->",
				events: []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				comments: []wireComment{
					{Body: "<!-- hive:blocked-on issue=o/r#4 -->"},
					{Body: "<!-- hive:blocked-on pr=o/r#2 -->"},
					{Body: "Any news?"},
				},
				targets: map[string]string{"/repos/o/r/pulls/2": `{"number":2,"state":"closed","merged":true}`},
			},
			wantRemoved: []string{"blocked"},
			wantLifted:  1,
		},
		{
			name:   "all body markers settled including a closed unmerged PR",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				body:   "<!-- hive:blocked-on pr=o/r#2 -->\n<!-- hive:blocked-on issue=o/r#4 -->",
				events: []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				targets: map[string]string{
					"/repos/o/r/pulls/2":           `{"number":2,"state":"closed","merged":false}`,
					"/repos/o/r/issues/2/comments": `[]`,
					"/repos/o/r/issues/4":          `{"number":4,"state":"closed","closed_at":"2026-10-15T01:00:00Z"}`,
					"/repos/o/r/issues/4/comments": `[]`,
				},
			},
			wantRemoved: []string{"blocked"},
			wantLifted:  1,
		},
		{
			name:   "open issue marker still holds when another named blocker merged",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				comments: []wireComment{{Body: "<!-- hive:blocked-on pr=o/r#2 -->\n<!-- hive:blocked-on issue=o/r#4 -->"}},
				timeline: []map[string]any{crossRefMergedPR(3, "2026-10-15T01:00:00Z")},
				targets: map[string]string{
					"/repos/o/r/pulls/2":  `{"number":2,"state":"closed","merged":true}`,
					"/repos/o/r/issues/4": `{"number":4,"state":"open"}`,
				},
			},
		},
		{
			name:   "new artifact wait supersedes settled PR markers",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events: []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				comments: []wireComment{
					{Body: "<!-- hive:blocked-on pr=o/r#2 -->\n<!-- hive:blocked-on pr=o/r#4 -->"},
					{Body: "<!-- hive:blocked-on artifact=report.json -->"},
				},
				timeline: []map[string]any{crossRefMergedPR(3, "2026-10-15T01:00:00Z")},
				targets: map[string]string{
					"/repos/o/r/pulls/2": `{"number":2,"state":"closed","merged":true}`,
					"/repos/o/r/pulls/4": `{"number":4,"state":"closed","merged":true}`,
				},
			},
		},
		{
			name:   "unreadable named PR is not evidence the block has ended",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked", body: "<!-- hive:blocked-on pr=o/r#2 -->",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPR(3, "2026-10-15T01:00:00Z")},
			},
		},
		{
			name:   "human-applied blocked is never lifted",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", "alice", "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-15T01:00:00Z")},
			},
		},
		{
			name:   "human re-applied after hive is never lifted",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events: []map[string]any{
					labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:00:00Z", "blocked"),
					labelEvent("unlabeled", "alice", "2026-10-14T18:30:00Z", "blocked"),
					labelEvent("labeled", "alice", "2026-10-14T19:00:00Z", "blocked"),
				},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-15T01:00:00Z")},
			},
		},
		{
			name:   "app hold without the sha-hold notice is not the sha sweep's",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-13T12:00:00Z", "hold")},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-14T20:00:00Z")},
			},
		},
		{
			name:   "PR merged before the park does not lift",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-14T10:00:00Z")},
			},
		},
		{
			name:   "open referencing PR does not lift",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPR(2, "")},
			},
		},
		{
			name:   "app-applied blocked lifted once every native blocker closed (#12522)",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 12450, label: "blocked",
				events:    []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-16T16:07:35Z", "blocked")},
				blockedBy: []map[string]any{blocker(12447, "closed")},
			},
			wantRemoved: []string{"blocked"},
			wantLifted:  1,
		},
		{
			name:   "blocked stays while any native blocker is open",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 12451, label: "blocked",
				events:    []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-16T16:14:20Z", "blocked")},
				blockedBy: []map[string]any{blocker(12447, "closed"), blocker(12448, "open")},
			},
		},
		{
			name:   "blocked without native blockers or a merged PR stays",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events: []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
			},
		},
		{
			name:   "human-applied blocked is not lifted by closed blockers",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:    []map[string]any{labelEvent("labeled", "alice", "2026-10-14T18:12:08Z", "blocked")},
				blockedBy: []map[string]any{blocker(2, "closed")},
			},
		},
		{
			name:   "hold is not lifted by closed blockers",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:    []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-13T12:00:00Z", "hold")},
				comments:  []wireComment{shaNotice},
				blockedBy: []map[string]any{blocker(2, "closed")},
			},
		},
		{
			// projectbluefin/common#1367: a person's intake PR that listed
			// the issue in a table merged, and lifted `blocked` from issues
			// parked on outside dependencies.
			name:   "merged PR by a person that only mentions the issue does not lift",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1120, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-09-23T17:19:17Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPRBy(1367, "2026-10-03T16:15:03Z", "castrojo", "testorg/console")},
			},
		},
		{
			name:   "merged PR by the configured AI author lifts",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPRBy(2, "2026-10-15T01:00:00Z", "hive-agent", "testorg/console")},
				aiAuthor: "hive-agent",
			},
			wantRemoved: []string{"blocked"},
			wantLifted:  1,
		},
		{
			name:   "App PR in a repo the hive does not watch does not lift",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-13T12:00:00Z", "hold")},
				comments: []wireComment{shaNotice},
				timeline: []map[string]any{crossRefMergedPRBy(2, "2026-10-14T20:00:00Z", testHiveAppBotLogin, "elsewhere/fork")},
			},
		},
		{
			name:   "cross-reference with no author or repo fails closed",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPRBy(2, "2026-10-15T01:00:00Z", "", "")},
			},
		},
		{
			name:   "no app bot login fails closed",
			appBot: "",
			fx: hardSuppressFixture{
				number: 1, label: "blocked",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-15T01:00:00Z")},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, removed, posted := runHardSuppressFixture(t, tc.appBot, tc.fx)
			if res.Lifted != tc.wantLifted {
				t.Errorf("Lifted = %d, want %d (result %+v)", res.Lifted, tc.wantLifted, res)
			}
			if fmt.Sprint(removed) != fmt.Sprint(tc.wantRemoved) {
				t.Errorf("removed = %v, want %v", removed, tc.wantRemoved)
			}
			if len(posted) != tc.wantLifted {
				t.Errorf("notes posted = %d, want %d", len(posted), tc.wantLifted)
			}
		})
	}
}

// A relay's `blocked` whose marker names the issue's own parent lifts once a
// part of that parent merges (hardSuppressLiftReason settles every named
// blocker through blockedOnRefState, as the blocked sweep does), and the lift
// records the part's merge time as the block's answer: the parent is still
// open, so noteBlockersClosed cannot read a closing time for it
// (hivecommons/hive#29166).
func TestHardSuppressLiftRecordsTheParentsPartMerge(t *testing.T) {
	const after = "2026-10-15T01:00:00Z"
	for _, tc := range []struct {
		name   string
		part   string // the part pull request on the parent's timeline
		lifted int
	}{
		{name: "a part of the parent merged", part: parentPartEventIn("testorg/console", "Refs o/r#4", after), lifted: 1},
		{name: "the parent's part is still open", part: parentPartEventIn("testorg/console", "Refs o/r#4", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const child = 29166
			fx := hardSuppressFixture{
				number: child, label: "blocked",
				comments: []wireComment{{Body: blockedOnIssueMarker("o/r", 4)}},
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				// blockedLabelApplied reads the child's timeline for the
				// `blocked` event; the part lives on the parent's.
				timeline: []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "blocked")},
				targets: map[string]string{
					// The child is a native sub-issue of o/r#4, its blocker.
					fmt.Sprintf("/repos/testorg/console/issues/%d", child): `{"number":29166,"state":"open","parent_issue_url":"https://api.github.com/repos/o/r/issues/4"}`,
					// The parent, still open: only its part has merged.
					"/repos/o/r/issues/4":          `{"number":4,"state":"open"}`,
					"/repos/o/r/issues/4/timeline": tc.part,
				},
			}
			res, removed, _ := runHardSuppressFixture(t, testHiveAppBotLogin, fx)
			wantRemoved := []string{}
			if tc.lifted == 1 {
				wantRemoved = []string{"blocked"}
			}
			if res.Lifted != tc.lifted || fmt.Sprint(removed) != fmt.Sprint(wantRemoved) {
				t.Fatalf("lifted = %d, removed = %v, result = %+v; want %d lifted", res.Lifted, removed, res, tc.lifted)
			}
			if tc.lifted != 1 {
				return
			}
			mergedAt, err := time.Parse(time.RFC3339, after)
			if err != nil {
				t.Fatal(err)
			}
			if rec, ok := stagelabels.Shared().Get(stagelabels.Key("testorg/console", child)); !ok || !rec.BlockerClosedAt.Equal(mergedAt) {
				t.Errorf("blocker closed at = %v, ok = %v; want the part's merge time %v", rec.BlockerClosedAt, ok, mergedAt)
			}
		})
	}
}

func TestHardSuppressLiftedNoteCarriesMarker(t *testing.T) {
	at, err := time.Parse(time.RFC3339, "2026-10-14T18:12:08Z")
	if err != nil {
		t.Fatal(err)
	}
	note := hardSuppressLiftedNote("blocked", at, "#11990 merged since")
	for _, want := range []string{hardSuppressLiftedMarker, "`blocked`", "#11990 merged since", "2026-10-14T18:12:08Z"} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q: %s", want, note)
		}
	}
}

func TestBlockersAllClosedRefs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/testorg/console/issues/5/dependencies/blocked_by", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustMarshal(t, []map[string]any{
			blocker(3, "closed"),
			{"number": 9, "state": "closed", "html_url": "https://github.com/other/repo/issues/9", "repository_url": "https://api.github.com/repos/other/repo"},
		}))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "testorg", []string{"console"})
	refs, err := c.blockersAllClosed(context.Background(), "testorg", "console", 5)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(refs); got != "[#3 other/repo#9]" {
		t.Errorf("refs = %s, want [#3 other/repo#9]", got)
	}
}
