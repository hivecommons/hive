package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/holdguard"
)

type holdGuardFixture struct {
	events   []map[string]any
	comments []map[string]any
	reviews  []map[string]any
	pr       map[string]any
	failPath string
}

func holdGuardTestClient(t *testing.T, f *holdGuardFixture) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.failPath != "" && strings.HasSuffix(r.URL.Path, f.failPath) {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		var payload any
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			payload = f.events
		case strings.HasSuffix(r.URL.Path, "/comments"):
			payload = f.comments
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			payload = f.reviews
		case strings.HasSuffix(r.URL.Path, "/pulls/7"):
			payload = f.pr
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widgets"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.SetAppBotLogin(testHiveAppBotLogin)
	return c
}

func holdGuardEvent(id int, actor, actorType, kind, at string) map[string]any {
	return map[string]any{"id": id, "event": kind, "actor": map[string]any{"login": actor, "type": actorType}, "label": map[string]any{"name": holdguard.ReHoldLabel}, "created_at": at}
}

func TestHoldGuardApprovedPkg(t *testing.T) {
	const head = "currenthead"
	trusted := func(login string) bool { return login == "merger" }
	base := func() *holdGuardFixture {
		return &holdGuardFixture{
			events: []map[string]any{holdGuardEvent(10, testHiveAppBotLogin, "Bot", "labeled", "2026-10-22T18:19:01Z")},
			comments: []map[string]any{{"id": 42, "user": map[string]any{"login": testHiveAppBotLogin, "type": "Bot"},
				"body": holdguard.CommentBody(holdguard.Drift{Moved: true, RecordedHeadSHA: "old", CurrentHeadSHA: head}), "created_at": "2026-10-22T18:19:00Z", "updated_at": "2026-10-22T18:19:00Z"}},
			reviews: []map[string]any{{"id": 1, "user": map[string]any{"login": "merger", "type": "User"}, "state": "APPROVED", "commit_id": head, "submitted_at": "2026-10-22T18:20:00Z"}},
		}
	}
	cases := []struct {
		name    string
		eventID int64
		change  func(*holdGuardFixture)
		want    bool
		wantErr bool
	}{
		{"legacy approval", 0, func(*holdGuardFixture) {}, true, false},
		{"recorded event approval", 10, func(*holdGuardFixture) {}, true, false},
		{"recorded event mismatch", 11, func(*holdGuardFixture) {}, false, false},
		{"unproven event", -1, func(*holdGuardFixture) {}, false, false},
		{"latest event unlabeled", 0, func(f *holdGuardFixture) {
			f.events = append(f.events, holdGuardEvent(11, testHiveAppBotLogin, "Bot", "unlabeled", "2026-10-22T18:21:00Z"))
		}, false, false},
		{"label by human", 0, func(f *holdGuardFixture) { f.events[0]["actor"] = map[string]any{"login": "person", "type": "User"} }, false, false},
		{"zero event time", 0, func(f *holdGuardFixture) { delete(f.events[0], "created_at") }, false, false},
		{"duplicate latest time", 0, func(f *holdGuardFixture) {
			f.events = append(f.events, holdGuardEvent(11, testHiveAppBotLogin, "Bot", "labeled", "2026-10-22T18:19:01Z"))
		}, false, false},
		{"duplicate previous time", 0, func(f *holdGuardFixture) {
			f.events = append(f.events,
				holdGuardEvent(11, "person", "User", "unlabeled", "2026-10-22T18:10:00Z"),
				holdGuardEvent(12, "person", "User", "labeled", "2026-10-22T18:10:00Z"))
		}, false, false},
		{"older events tracked as previous", 0, func(f *holdGuardFixture) {
			f.events = append(f.events,
				holdGuardEvent(11, "person", "User", "labeled", "2026-10-22T18:00:00Z"),
				holdGuardEvent(12, "person", "User", "unlabeled", "2026-10-22T18:10:00Z"))
		}, true, false},
		{"notice before previous transition", 0, func(f *holdGuardFixture) {
			f.events = append(f.events, holdGuardEvent(11, "person", "User", "unlabeled", "2026-10-22T18:19:00Z"))
		}, false, false},
		{"stale legacy notice", 0, func(f *holdGuardFixture) {
			f.comments[0]["created_at"], f.comments[0]["updated_at"] = "2026-10-22T18:10:00Z", "2026-10-22T18:10:00Z"
		}, false, false},
		{"stale notice with recorded event", 10, func(f *holdGuardFixture) {
			f.comments[0]["created_at"], f.comments[0]["updated_at"] = "2026-10-22T18:10:00Z", "2026-10-22T18:10:00Z"
		}, true, false},
		{"edited notice", 0, func(f *holdGuardFixture) { f.comments[0]["updated_at"] = "2026-10-22T18:19:30Z" }, false, false},
		{"duplicate notice", 0, func(f *holdGuardFixture) { f.comments = append(f.comments, f.comments[0]) }, false, false},
		{"unrelated comment", 0, func(f *holdGuardFixture) {
			f.comments = append(f.comments, map[string]any{"id": 43, "user": map[string]any{"login": "x", "type": "User"}, "body": "lgtm", "created_at": "2026-10-22T18:19:00Z"})
		}, true, false},
		{"no notice", 0, func(f *holdGuardFixture) { f.comments = nil }, false, false},
		{"approval of old head", 0, func(f *holdGuardFixture) { f.reviews[0]["commit_id"] = "old" }, false, false},
		{"approval before notice", 0, func(f *holdGuardFixture) { f.reviews[0]["submitted_at"] = "2026-10-22T18:18:00Z" }, false, false},
		{"approval missing time", 0, func(f *holdGuardFixture) { delete(f.reviews[0], "submitted_at") }, false, false},
		{"untrusted approver", 0, func(f *holdGuardFixture) { f.reviews[0]["user"] = map[string]any{"login": "stranger", "type": "User"} }, false, false},
		{"bot approver", 0, func(f *holdGuardFixture) { f.reviews[0]["user"] = map[string]any{"login": "merger", "type": "Bot"} }, false, false},
		{"hive account approver", 0, func(f *holdGuardFixture) {
			f.reviews[0]["user"] = map[string]any{"login": testHiveAppBotLogin, "type": "User"}
		}, false, false},
		{"events error", 0, func(f *holdGuardFixture) { f.failPath = "/events" }, false, true},
		{"comments error", 0, func(f *holdGuardFixture) { f.failPath = "/comments" }, false, true},
		{"reviews error", 0, func(f *holdGuardFixture) { f.failPath = "/reviews" }, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			tc.change(f)
			c := holdGuardTestClient(t, f)
			got, err := c.HoldGuardApproved(context.Background(), "widgets", 7, head, tc.eventID, func(l string) bool { return trusted(l) || l == testHiveAppBotLogin })
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("approved = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHoldGuardApprovedGuards(t *testing.T) {
	var nilClient *Client
	if ok, err := nilClient.HoldGuardApproved(context.Background(), "widgets", 7, "h", 0, func(string) bool { return true }); ok || err != nil {
		t.Fatalf("nil client = %v, %v", ok, err)
	}
	c := holdGuardTestClient(t, &holdGuardFixture{})
	for _, tc := range []struct {
		head    string
		eventID int64
		trusted func(string) bool
	}{
		{"", 0, func(string) bool { return true }},
		{"h", -2, func(string) bool { return true }},
		{"h", 0, nil},
	} {
		if ok, err := c.HoldGuardApproved(context.Background(), "widgets", 7, tc.head, tc.eventID, tc.trusted); ok || err != nil {
			t.Fatalf("guard %+v = %v, %v", tc, ok, err)
		}
	}
	c.SetAppBotLogin("")
	if ok, err := c.HoldGuardApproved(context.Background(), "widgets", 7, "h", 0, func(string) bool { return true }); ok || err != nil {
		t.Fatalf("no app login = %v, %v", ok, err)
	}
}

func TestHoldGuardHeadApproval(t *testing.T) {
	const head = "currenthead"
	trusted := func(login string) bool { return login == "merger" || login == testHiveAppBotLogin }
	approve := func(login, typ, commit, at string) map[string]any {
		return map[string]any{"id": 1, "user": map[string]any{"login": login, "type": typ}, "state": "APPROVED", "commit_id": commit, "submitted_at": at}
	}
	cases := []struct {
		name      string
		reviews   []map[string]any
		failPath  string
		wantLogin string
		wantOK    bool
		wantErr   bool
	}{
		{"trusted approval of current head", []map[string]any{approve("merger", "User", head, "2026-12-20T14:47:11Z")}, "", "merger", true, false},
		{"approval of old head", []map[string]any{approve("merger", "User", "oldhead", "2026-12-20T14:47:11Z")}, "", "", false, false},
		{"untrusted approver", []map[string]any{approve("stranger", "User", head, "2026-12-20T14:47:11Z")}, "", "", false, false},
		{"bot approver", []map[string]any{approve("merger", "Bot", head, "2026-12-20T14:47:11Z")}, "", "", false, false},
		{"hive account approver", []map[string]any{approve(testHiveAppBotLogin, "User", head, "2026-12-20T14:47:11Z")}, "", "", false, false},
		{"approval missing time", []map[string]any{{"id": 1, "user": map[string]any{"login": "merger", "type": "User"}, "state": "APPROVED", "commit_id": head}}, "", "", false, false},
		{"later changes requested", []map[string]any{
			approve("merger", "User", head, "2026-12-20T14:47:11Z"),
			{"id": 2, "user": map[string]any{"login": "merger", "type": "User"}, "state": "CHANGES_REQUESTED", "commit_id": head, "submitted_at": "2026-12-20T14:50:00Z"},
		}, "", "", false, false},
		{"reviews error", nil, "/reviews", "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := holdGuardTestClient(t, &holdGuardFixture{reviews: tc.reviews, failPath: tc.failPath})
			login, ok, err := c.HoldGuardHeadApproval(context.Background(), "widgets", 7, head, trusted)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if ok != tc.wantOK || login != tc.wantLogin {
				t.Fatalf("approval = (%q, %v), want (%q, %v)", login, ok, tc.wantLogin, tc.wantOK)
			}
		})
	}
}

func TestHoldGuardHeadStillHeldPkg(t *testing.T) {
	pr := func(state, sha string, labels ...string) map[string]any {
		ls := make([]map[string]any, 0, len(labels))
		for _, l := range labels {
			ls = append(ls, map[string]any{"name": l})
		}
		return map[string]any{"number": 7, "state": state, "head": map[string]any{"sha": sha}, "labels": ls}
	}
	for _, tc := range []struct {
		name    string
		f       holdGuardFixture
		want    bool
		wantErr bool
	}{
		{"held", holdGuardFixture{pr: pr("open", "h", "other", holdguard.ReHoldLabel)}, true, false},
		{"label gone", holdGuardFixture{pr: pr("open", "h", "other")}, false, false},
		{"head moved", holdGuardFixture{pr: pr("open", "x", holdguard.ReHoldLabel)}, false, false},
		{"closed", holdGuardFixture{pr: pr("closed", "h", holdguard.ReHoldLabel)}, false, false},
		{"error", holdGuardFixture{failPath: "/pulls/7"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := holdGuardTestClient(t, &tc.f)
			got, err := c.HoldGuardHeadStillHeld(context.Background(), "widgets", 7, "h")
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("got %v, %v; want %v, err=%v", got, err, tc.want, tc.wantErr)
			}
		})
	}
	var nilClient *Client
	if ok, err := nilClient.HoldGuardHeadStillHeld(context.Background(), "widgets", 7, "h"); ok || err != nil {
		t.Fatalf("nil client = %v, %v", ok, err)
	}
}

func TestHoldGuardLabelEventPkg(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		f                    holdGuardFixture
		wantID               int64
		wantLabeled, wantOwn bool
		wantErr              bool
	}{
		{"none", holdGuardFixture{events: []map[string]any{}}, 0, false, false, false},
		{"own labeled", holdGuardFixture{events: []map[string]any{
			holdGuardEvent(5, "person", "User", "unlabeled", "2026-10-22T18:00:00Z"),
			holdGuardEvent(6, testHiveAppBotLogin, "Bot", "labeled", "2026-10-22T18:01:00Z"),
		}}, 6, true, true, false},
		{"human unlabeled", holdGuardFixture{events: []map[string]any{holdGuardEvent(6, "person", "User", "unlabeled", "2026-10-22T18:01:00Z")}}, 6, false, false, false},
		{"missing id", holdGuardFixture{events: []map[string]any{holdGuardEvent(0, testHiveAppBotLogin, "Bot", "labeled", "2026-10-22T18:01:00Z")}}, 0, false, false, true},
		{"ambiguous", holdGuardFixture{events: []map[string]any{
			holdGuardEvent(5, "person", "User", "unlabeled", "2026-10-22T18:01:00Z"),
			holdGuardEvent(6, testHiveAppBotLogin, "Bot", "labeled", "2026-10-22T18:01:00Z"),
		}}, 0, false, false, true},
		{"read error", holdGuardFixture{failPath: "/events"}, 0, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := holdGuardTestClient(t, &tc.f)
			id, labeled, own, err := c.HoldGuardLabelEvent(context.Background(), "widgets", 7)
			if (err != nil) != tc.wantErr || id != tc.wantID || labeled != tc.wantLabeled || own != tc.wantOwn {
				t.Fatalf("got (%d, %v, %v, %v)", id, labeled, own, err)
			}
		})
	}
	var nilClient *Client
	if _, _, _, err := nilClient.HoldGuardLabelEvent(context.Background(), "widgets", 7); err == nil {
		t.Fatal("nil client: want error")
	}
}
