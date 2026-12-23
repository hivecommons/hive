package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/holdguard"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The guard's own re-hold may be lifted by a standing trusted approval, but
// only when GitHub proves that approval covers this specific re-hold and head.
func TestHoldGuardReholdApproval(t *testing.T) {
	const app = "kubestellar-hive[bot]"
	const head = "currenthead"
	type fixture struct {
		events        []map[string]any
		comments      []map[string]any
		reviews       []map[string]any
		liveHead      string
		failPath      string
		denyWriteback bool
		author        string
		firstHold     bool
	}
	event := func(actor, kind, label, at string) map[string]any {
		return map[string]any{"id": 1, "event": kind, "actor": map[string]any{"login": actor, "type": "Bot"}, "label": map[string]any{"name": label}, "created_at": at}
	}
	review := func(login, userType, state, sha, at string) map[string]any {
		return map[string]any{"id": 1, "user": map[string]any{"login": login, "type": userType}, "state": state, "commit_id": sha, "submitted_at": at}
	}
	base := func() fixture {
		return fixture{
			events:   []map[string]any{event(app, "labeled", holdguard.ReHoldLabel, "2026-10-22T18:19:01Z")},
			comments: []map[string]any{{"id": 42, "user": map[string]any{"login": app, "type": "Bot"}, "body": holdguard.CommentBody(holdguard.Drift{Moved: true, RecordedHeadSHA: "oldhead", CurrentHeadSHA: head}), "created_at": "2026-10-22T18:19:00Z", "updated_at": "2026-10-22T18:19:00Z"}},
			reviews:  []map[string]any{review("merger", "User", "APPROVED", head, "2026-10-22T18:20:00Z")},
			liveHead: head,
			author:   app,
		}
	}
	cases := []struct {
		name        string
		change      func(*fixture)
		wantRelease bool
	}{
		{"trusted current-head approval", func(*fixture) {}, true},
		{"old head", func(f *fixture) { f.reviews[0]["commit_id"] = "oldhead" }, false},
		{"old review", func(f *fixture) { f.reviews[0]["submitted_at"] = "2026-10-22T18:18:59Z" }, false},
		{"review at comment timestamp", func(f *fixture) { f.reviews[0]["submitted_at"] = "2026-10-22T18:19:00Z" }, false},
		{"legacy same-second provenance", func(f *fixture) { f.events[0]["created_at"] = "2026-10-22T18:19:00Z" }, false},
		{"bot approval", func(f *fixture) { f.reviews[0]["user"] = map[string]any{"login": "merger", "type": "Bot"} }, false},
		{"untrusted approval", func(f *fixture) { f.reviews[0]["user"] = map[string]any{"login": "stranger", "type": "User"} }, false},
		{"dismissed approval", func(f *fixture) { f.reviews[0]["state"] = "DISMISSED" }, false},
		{"superseded approval", func(f *fixture) {
			r := review("merger", "User", "CHANGES_REQUESTED", head, "2026-10-22T18:21:00Z")
			r["id"] = 2
			f.reviews = append(f.reviews, r)
		}, false},
		{"independent later hold", func(f *fixture) {
			a := event("person", "unlabeled", holdguard.ReHoldLabel, "2026-10-22T18:21:00Z")
			a["id"] = 2
			b := event("person", "labeled", holdguard.ReHoldLabel, "2026-10-22T18:22:00Z")
			b["id"] = 3
			f.events = append(f.events, a, b)
		}, false},
		{"forged comment", func(f *fixture) { f.comments[0]["user"] = map[string]any{"login": "stranger", "type": "User"} }, false},
		{"no guard comment", func(f *fixture) { f.comments = nil }, false},
		{"events read failure", func(f *fixture) { f.failPath = "/events" }, false},
		{"comments read failure", func(f *fixture) { f.failPath = "/comments" }, false},
		{"reviews read failure", func(f *fixture) { f.failPath = "/reviews" }, false},
		{"live head read failure", func(f *fixture) { f.failPath = "/pulls/7" }, false},
		{"live head moved", func(f *fixture) { f.liveHead = "newhead" }, false},
		{"writeback denied for foreign PR", func(f *fixture) { f.author = "human-contributor"; f.denyWriteback = true }, false},
		{"first-hold snapshot is never probed", func(f *fixture) { f.firstHold = true }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			tc.change(&f)
			var removed []string
			var eventReads int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/events") {
					eventReads++
				}
				if r.Method == http.MethodGet && f.failPath != "" && strings.HasSuffix(r.URL.Path, f.failPath) {
					http.Error(w, "unavailable", http.StatusInternalServerError)
					return
				}
				var payload any
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
					payload = f.events
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
					payload = f.comments
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/reviews"):
					payload = f.reviews
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/7"):
					payload = map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": f.liveHead}, "labels": []map[string]any{{"name": holdguard.ReHoldLabel}}}
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/commits"):
					payload = []any{}
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
					removed = append(removed, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
					w.WriteHeader(http.StatusOK)
					return
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(payload)
			}))
			t.Cleanup(server.Close)
			client := github.NewClientForTest(server.URL, "acme", []string{"widgets"}, discardLogger())
			client.SetAppBotLogin(app)
			if f.denyWriteback {
				client.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"acme/widgets": {Mode: writeback.RepoModeOff}}}, writeback.Deps{}, ""))
			}
			cfg := escalationTestConfig()
			cfg.Dashboard.AuthorizedUsers = []string{"merger:merger"}
			if f.firstHold {
				newTestHoldGuardStore(t).Snapshot("acme/widgets", 7, head, nil)
			} else {
				// A re-hold recorded before ReHoldEventID existed: the field is absent.
				path := filepath.Join(t.TempDir(), "hold-guard.json")
				now := time.Now().UTC().Format(time.RFC3339)
				legacy := `{"acme/widgets#7":{"head_sha":"` + head + `","observed_held_head_sha":"` + head + `","held_at":"` + now + `","updated_at":"` + now + `"}}`
				if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
					t.Fatal(err)
				}
				swapHoldGuardStore(t, holdguard.Load(path))
			}
			actionable := heldActionable(github.HoldItem{Repo: "widgets", Number: 7, Type: "pr", Author: f.author, HeadSHA: head, Labels: []string{holdguard.ReHoldLabel}})
			actionable.PRs.Held = []github.PullRequest{{Repo: "widgets", Number: 7, Author: f.author, AppAuthored: f.author == app, HeadSHA: head, Labels: []string{holdguard.ReHoldLabel}}}
			enforceHoldGuard(context.Background(), cfg, client, client, actionable, discardLogger())
			if tc.wantRelease {
				if len(removed) != 1 || removed[0] != holdguard.ReHoldLabel {
					t.Fatalf("removed labels = %v, want only %s", removed, holdguard.ReHoldLabel)
				}
			} else if len(removed) != 0 {
				t.Fatalf("removed labels = %v, want none", removed)
			}
			if f.firstHold && eventReads != 0 {
				t.Fatalf("first-hold snapshot read label events %d times, want no approval probe", eventReads)
			}
		})
	}
}

// GitHub timestamps have one-second resolution. The guard's sequential
// comment and label writes commonly share that timestamp; its own persisted
// provenance must still allow a subsequent review to resolve that episode.
func TestHoldGuardReholdApprovalSameSecondAfterRestart(t *testing.T) {
	const app = "kubestellar-hive[bot]"
	const head = "currenthead"
	const stamp = "2026-10-22T18:19:00Z"
	for _, tc := range []struct {
		name               string
		failEventRead      int
		changeEvent        bool
		changeBeforeDelete bool
		wantRelease        bool
	}{
		{name: "verified proof survives restart", wantRelease: true},
		{name: "pre-label event read fails", failEventRead: 1},
		{name: "post-label event read fails", failEventRead: 2},
		{name: "later label event replaces proof", changeEvent: true},
		{name: "label event changes before deletion", changeBeforeDelete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var eventReads int
			var approvalTick bool
			var approvalEventReads int
			commentStamp := stamp
			if tc.failEventRead != 0 {
				// A legacy timestamp-only fallback would otherwise accept this.
				commentStamp = "2026-10-22T18:18:59Z"
			}
			var comment string
			var held bool
			var removed []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload any
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
					payload = []any{}
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/commits"):
					payload = []any{}
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
					var body struct {
						Body string `json:"body"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decoding comment: %v", err)
					}
					comment = body.Body
					w.WriteHeader(http.StatusCreated)
					payload = map[string]any{"id": 42}
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
					held = true
					payload = []any{}
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
					if approvalTick {
						approvalEventReads++
					} else {
						eventReads++
						if eventReads == tc.failEventRead {
							http.Error(w, "unavailable", http.StatusInternalServerError)
							return
						}
					}
					payload = []map[string]any{}
					if held {
						id := 101
						if approvalTick && (tc.changeEvent || (tc.changeBeforeDelete && approvalEventReads > 1)) {
							id = 102
						}
						payload = []map[string]any{{"id": id, "event": "labeled", "actor": map[string]any{"login": app, "type": "Bot"}, "label": map[string]any{"name": holdguard.ReHoldLabel}, "created_at": stamp}}
					}
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
					payload = []map[string]any{{"id": 42, "user": map[string]any{"login": app, "type": "Bot"}, "body": comment, "created_at": commentStamp, "updated_at": commentStamp}}
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/reviews"):
					// The approval arrives only after the guard has re-held: a trusted APPROVED
					// review of the live head present on the first pass would be accepted as
					// the head itself (#25725) and never create the re-hold under test.
					payload = []map[string]any{}
					if approvalTick {
						payload = []map[string]any{{"id": 1, "user": map[string]any{"login": "merger", "type": "User"}, "state": "APPROVED", "commit_id": head, "submitted_at": "2026-10-22T18:20:00Z"}}
					}
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/7"):
					payload = map[string]any{"number": 7, "state": "open", "head": map[string]any{"sha": head}, "labels": []map[string]any{{"name": holdguard.ReHoldLabel}}}
				case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
					removed = append(removed, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
					held = false
					w.WriteHeader(http.StatusOK)
					return
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(payload)
			}))
			t.Cleanup(server.Close)
			client := github.NewClientForTest(server.URL, "acme", []string{"widgets"}, discardLogger())
			client.SetAppBotLogin(app)
			cfg := escalationTestConfig()
			cfg.Dashboard.AuthorizedUsers = []string{"merger:merger"}
			path := filepath.Join(t.TempDir(), "hold-guard.json")
			store := holdguard.Load(path)
			swapHoldGuardStore(t, store)
			store.Snapshot("acme/widgets", 7, "oldhead", nil)
			pr := github.PullRequest{Repo: "widgets", Number: 7, Author: app, AppAuthored: true, HeadSHA: head}
			if got := enforceHoldGuard(context.Background(), cfg, client, client, actionableWith(pr), discardLogger()); !got["widgets/7"] {
				t.Fatalf("drift did not block merge: %v", got)
			}
			if !held || !strings.Contains(comment, holdguard.CommentHeadingPhrase) {
				t.Fatalf("guard did not create the re-hold: held=%v comment=%q", held, comment)
			}

			// Reload the sidecar rather than relying on in-memory provenance.
			swapHoldGuardStore(t, holdguard.Load(path))
			approvalTick = true
			pr.Labels = []string{holdguard.ReHoldLabel}
			actionable := heldActionable(github.HoldItem{Repo: "widgets", Number: 7, Type: "pr", Author: app, HeadSHA: head, Labels: pr.Labels})
			actionable.PRs.Held = []github.PullRequest{pr}
			enforceHoldGuard(context.Background(), cfg, client, client, actionable, discardLogger())
			if tc.wantRelease {
				if held || len(removed) != 1 || removed[0] != holdguard.ReHoldLabel {
					t.Fatalf("trusted approval: held=%v removed=%v", held, removed)
				}
			} else if !held || len(removed) != 0 {
				t.Fatalf("ambiguous re-hold provenance must retain label: held=%v removed=%v", held, removed)
			}
		})
	}
}
