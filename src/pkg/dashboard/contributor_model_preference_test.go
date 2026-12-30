package dashboard

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
)

const (
	preferredModelForTest = "claude-opus-5-5"
	unlistedModelForTest  = "rits/zai-org/glm-5-3"
	// preferenceReason is the reason a kept item is counted and answered under.
	preferenceReason = "model_preference"
)

func modelPreferenceRelay(hub *ContributeWSHub, login, connID, model string) *ContributorConnection {
	c := rotationRelay(hub, login, connID)
	c.model = model
	return c
}

// modelPreferenceHive is a hive that prefers Claude Opus 5, in one workflow.
func modelPreferenceHive(t *testing.T, simple bool) (*Server, *ContributeWSHub) {
	t.Helper()
	s, hub := rotationTwoContributors(t)
	simpleMode(s, simple)
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	return s, hub
}

func wantHandedIssue(t *testing.T, who string, msg *WSMessage, number int) {
	t.Helper()
	if msg == nil || msg.Type != "task_assign" || msg.Number != number {
		t.Fatalf("%s was handed %+v, want #%d", who, msg, number)
	}
}

func wantKeptForPreferredModel(t *testing.T, who string, msg *WSMessage) {
	t.Helper()
	if msg == nil || msg.Type != "task_unavailable" || msg.Filtered[preferenceReason] != 1 {
		t.Fatalf("%s got %+v, want the item kept for the preferred model", who, msg)
	}
}

// The unlisted model asks first, as it would when it polls more often. The
// item goes to the idle worker on the preferred model, in both workflows, and
// the unlisted model gets the next one.
func TestModelPreferenceOrder(t *testing.T) {
	for name, simple := range map[string]bool{"simple workflow": true, "detailed workflow": false} {
		t.Run(name, func(t *testing.T) {
			s, hub := modelPreferenceHive(t, simple)
			unlisted := modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest)
			preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)
			hub.selectTask(preferred)
			rotationSetIssues(s, 1)
			msg := hub.selectTask(unlisted)
			wantKeptForPreferredModel(t, "the unlisted model", msg)
			if hint := int(rotationRetryAfter(config.DefaultRoundRobinTurnPassAfter) / time.Second); msg.RetryAfterS != hint {
				t.Errorf("retry_after_s = %d, want %d", msg.RetryAfterS, hint)
			}
			wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 1)
			rotationSetIssues(s, 1, 2)
			wantHandedIssue(t, "the unlisted model", hub.selectTask(unlisted), 2)
		})
	}
}

// A preferred worker that never comes back costs the item one bounded wait.
func TestModelPreferenceLapses(t *testing.T) {
	s, hub := modelPreferenceHive(t, true)
	unlisted := modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest)
	hub.selectTask(modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest))
	rotationSetIssues(s, 1)
	wantKeptForPreferredModel(t, "the unlisted model", hub.selectTask(unlisted))
	rot := s.contributorRotationStore()
	rot.mu.Lock()
	for _, res := range rot.lanes[rotationTestRole].reserved {
		res.until = time.Now().Add(-time.Second)
	}
	rot.mu.Unlock()
	// The preferred worker still counts as idle, and must not get it kept again.
	wantHandedIssue(t, "the unlisted model", hub.selectTask(unlisted), 1)
}

// One contributor's own workers are ordered by model too.
func TestModelPreferenceWithinOneLogin(t *testing.T) {
	s, hub := modelPreferenceHive(t, true)
	unlisted := modelPreferenceRelay(hub, "alice", "conn-alice-1", unlistedModelForTest)
	preferred := modelPreferenceRelay(hub, "alice", "conn-alice-2", preferredModelForTest)
	hub.selectTask(preferred)
	rotationSetIssues(s, 1)
	wantKeptForPreferredModel(t, "the unlisted model", hub.selectTask(unlisted))
	wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 1)
}

// Rework follows the same order as tasks.
func TestModelPreferenceRework(t *testing.T) {
	hub, s := covK2Hub(t)
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	hub.fixPushAccessHook = fixAccessByLogin(nil, fixAccessAllowed)
	unlisted := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	unlisted.role, unlisted.model = rotationTestRole, unlistedModelForTest
	preferred := fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	preferred.role, preferred.model = rotationTestRole, preferredModelForTest
	hub.selectFixOnlyTask(preferred)
	if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "abc", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
		t.Fatal("setup: the rework item was not queued")
	}
	if msg := hub.selectFixOnlyTask(unlisted); msg == nil || msg.Type != "task_unavailable" || !strings.Contains(msg.Message, "a model this hive prefers") {
		t.Fatalf("the unlisted model's fix ready = %+v, want the rework kept for the preferred model", msg)
	}
	wantHandedIssue(t, "the preferred model", hub.selectFixOnlyTask(preferred), 5)
}

// A role-work (REST) worker says which model it runs on its claim.
func TestModelPreferenceREST(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		code        int
	}{
		{"unlisted model", unlistedModelForTest, http.StatusConflict},
		{"no model sent", "", http.StatusConflict},
		{"preferred model", preferredModelForTest, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub := modelPreferenceHive(t, false)
			hub.selectTask(modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest))
			rotationSetIssues(s, 1)
			rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
				map[string]any{"role": rotationTestRole, "repo": oneWorkerRepo, "number": 1, "instance": "farm-w1", "model": tc.model})
			kept := strings.Contains(rec.Body.String(), `"withheld_reason":"`+preferenceReason+`"`)
			if rec.Code != tc.code || kept != (tc.code == http.StatusConflict) {
				t.Errorf("claim = %d, kept for a preferred model %t, want %d", rec.Code, kept, tc.code)
			}
		})
	}
}

func TestModelPreferenceSetting(t *testing.T) {
	srv := newFullServer(t)
	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/api/config/governor/hub", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		markOwnerRequest(req)
		srv.handleGovernorHub(w, req)
		return w.Code
	}
	saved := func() []string { return srv.deps.Config.Hub.ContributeModelPreference }
	if code := put(`{"contribute_model_preference":[" claude-opus-5*  gpt-6* ","","glm-5.3"]}`); code != http.StatusOK ||
		!slices.Equal(saved(), []string{"claude-opus-5* gpt-6*", "glm-5.3"}) {
		t.Fatalf("save = %d with %q, want 200 with two groups", code, saved())
	}
	if code := put(`{"contribute_model_preference":["/gpt-(/"]}`); code != http.StatusBadRequest || len(saved()) != 2 {
		t.Fatalf("an invalid pattern = %d with %q, want 400 and the saved groups kept", code, saved())
	}
	if code := put(`{"contribute_model_preference":[]}`); code != http.StatusOK || len(saved()) != 0 {
		t.Fatalf("clearing = %d with %q, want 200 with none", code, saved())
	}
	page := indexHTML(t)
	for _, want := range []string{"yamlHint('hub.contribute_model_preference[]')", `data-change-action="setContributeModelPreferenceFromText"`} {
		if !strings.Contains(page, want) {
			t.Errorf("static/index.html does not contain %q", want)
		}
	}
}

// A save refused for its model preference applies none of its other fields.
func TestModelPreferenceRefusedSaveAppliesNothing(t *testing.T) {
	srv := newFullServer(t)
	hub := &srv.deps.Config.Hub
	hub.ContributeSuspended = false
	hub.ContributeAllowModels = []string{"claude-*"}
	req := httptest.NewRequest(http.MethodPut, "/api/config/governor/hub",
		strings.NewReader(`{"contribute_suspended":true,"contribute_allow_models":["gpt-*"],"contribute_model_preference":["/gpt-(/"]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	markOwnerRequest(req)
	srv.handleGovernorHub(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("an invalid pattern = %d, want 400", w.Code)
	}
	if hub.ContributeSuspended || !slices.Equal(hub.ContributeAllowModels, []string{"claude-*"}) {
		t.Fatalf("after a refused save: suspended %t, allowed models %q, want the live settings unchanged", hub.ContributeSuspended, hub.ContributeAllowModels)
	}
}

// Bob's turn among equally preferred workers also keeps the item from a less
// preferred one. When it lapses, carol's preferred worker must not have the
// item kept from that worker for a second bound.
func TestModelPreferenceWaitsOneBoundAfterATurn(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ask := func(login string, rank int) {
		r.Ask(rotationAsk{Role: rotationTestRole, Worker: login + "-w1", Login: login, Rank: rank}, now)
	}
	decide := func(login string, rank int) rotationVerdict {
		cfg := rotationTestSettings
		cfg.AskerRank = rank
		return r.Decide(rotationTestRole, login, rotationTestIssue(2), cfg, now)
	}
	// Carol was served last, so the next item is bob's turn.
	ask("carol", 0)
	r.Grant(rotationTestRole, "carol-w1", "carol", rotationTestIssue(1), false, now)
	ask("carol", 0)
	ask("bob", 0)
	ask("alice", 1)
	if v := decide("carol", 0); !v.Withheld || v.For != "bob" {
		t.Fatalf("setup: carol's verdict = %+v, want the item kept for bob's turn", v)
	}
	if v := decide("alice", 1); !v.Withheld || v.For != "bob" {
		t.Fatalf("setup: alice's verdict = %+v, want the item kept for bob", v)
	}
	now = now.Add(rotationTestSettings.TurnPassAfter)
	ask("carol", 0)
	ask("alice", 1)
	if v := decide("alice", 1); v.Withheld {
		t.Fatalf("alice's verdict after one bound = %+v, want the item offered to her", v)
	}
}

// With the round-robin off, an item kept for a preferred worker goes to an
// equally preferred worker of another contributor that asks, while a less
// preferred one still waits (#28223).
func TestModelPreferenceKeptItemOpenToEqualRankWhenPreferenceOnly(t *testing.T) {
	for _, preferenceOnly := range []bool{true, false} {
		r := newContributorRotation("")
		now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		ask := func(login string, rank int) {
			r.Ask(rotationAsk{Role: rotationTestRole, Worker: login + "-w1", Login: login, Rank: rank}, now)
		}
		decide := func(login string, rank int) rotationVerdict {
			cfg := rotationTestSettings
			cfg.AskerRank = rank
			cfg.PreferenceOnly = preferenceOnly
			return r.Decide(rotationTestRole, login, rotationTestIssue(1), cfg, now)
		}
		ask("bob", 0)
		ask("carol", 0)
		ask("alice", 2)
		if v := decide("alice", 2); !v.Withheld || v.For != "bob" {
			t.Fatalf("preferenceOnly=%t: setup: alice's verdict = %+v, want the item kept for bob", preferenceOnly, v)
		}
		v := decide("carol", 0)
		if preferenceOnly && v.Withheld {
			t.Fatalf("carol's verdict = %+v, want the item offered to an equally preferred worker", v)
		}
		if !preferenceOnly && (!v.Withheld || v.For != "bob") {
			t.Fatalf("carol's verdict = %+v with the round-robin on, want the item kept for bob's turn", v)
		}
		if v := decide("alice", 2); !v.Withheld {
			t.Fatalf("preferenceOnly=%t: alice's verdict = %+v, want the less preferred worker to wait", preferenceOnly, v)
		}
	}
}
