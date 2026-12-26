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
