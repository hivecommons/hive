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
	lateNotice := wireComment{User: wireUser{testHiveAppBotLogin}, Body: shaHoldComment, CreatedAt: "2026-10-14T19:00:01Z"}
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
			name:   "human-applied hold is never lifted",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", "alice", "2026-10-14T18:12:08Z", "hold")},
				comments: []wireComment{lateNotice},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-15T01:00:00Z")},
			},
		},
		{
			name:   "human re-applied after hive is never lifted",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events: []map[string]any{
					labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:00:00Z", "hold"),
					labelEvent("unlabeled", "alice", "2026-10-14T18:30:00Z", "hold"),
					labelEvent("labeled", "alice", "2026-10-14T19:00:00Z", "hold"),
				},
				comments: []wireComment{lateNotice},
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
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "hold")},
				comments: []wireComment{lateNotice},
				timeline: []map[string]any{crossRefMergedPR(2, "2026-10-14T10:00:00Z")},
			},
		},
		{
			name:   "open referencing PR does not lift",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "hold")},
				comments: []wireComment{lateNotice},
				timeline: []map[string]any{crossRefMergedPR(2, "")},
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
				number: 1120, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-09-23T17:19:17Z", "hold")},
				comments: []wireComment{shaNotice},
				timeline: []map[string]any{crossRefMergedPRBy(1367, "2026-10-03T16:15:03Z", "castrojo", "testorg/console")},
			},
		},
		{
			name:   "merged PR by the configured AI author lifts",
			appBot: testHiveAppBotLogin,
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "hold")},
				comments: []wireComment{lateNotice},
				timeline: []map[string]any{crossRefMergedPRBy(2, "2026-10-15T01:00:00Z", "hive-agent", "testorg/console")},
				aiAuthor: "hive-agent",
			},
			wantRemoved: []string{"hold"},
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
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "hold")},
				comments: []wireComment{lateNotice},
				timeline: []map[string]any{crossRefMergedPRBy(2, "2026-10-15T01:00:00Z", "", "")},
			},
		},
		{
			name:   "no app bot login fails closed",
			appBot: "",
			fx: hardSuppressFixture{
				number: 1, label: "hold",
				events:   []map[string]any{labelEvent("labeled", testHiveAppBotLogin, "2026-10-14T18:12:08Z", "hold")},
				comments: []wireComment{lateNotice},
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
