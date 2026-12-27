package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// modelPreferenceReworkHive is a hive that prefers Claude Opus 5, with an idle
// unlisted relay of alice and an idle preferred relay of bob.
func modelPreferenceReworkHive(t *testing.T, unlistedRole, preferredRole string, bobAccess fixAccess) (hub *ContributeWSHub, s *Server, unlisted, preferred *ContributorConnection) {
	t.Helper()
	hub, s = covK2Hub(t)
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	hub.fixPushAccessHook = fixAccessByLogin(map[string]fixAccess{"bob": bobAccess}, fixAccessAllowed)
	unlisted = fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	unlisted.role, unlisted.model = unlistedRole, unlistedModelForTest
	preferred = fixConn(hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	preferred.role, preferred.model = preferredRole, preferredModelForTest
	return hub, s, unlisted, preferred
}

func modelPreferenceQueueFix(t *testing.T, hub *ContributeWSHub) {
	t.Helper()
	if !hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 5, HeadSHA: "abc", Author: "carol", OpenedAt: time.Now().Add(-time.Hour)}) {
		t.Fatal("setup: the rework item was not queued")
	}
}

// A queued fix can be taken by a relay of any role and by one with no role:
// the preferred model gets it whichever role asks first.
func TestModelPreferenceReworkAcrossRoles(t *testing.T) {
	for _, tc := range []struct{ name, unlistedRole, preferredRole string }{
		{"role asks first", rotationTestRole, ""},
		{"no role asks first", "", rotationTestRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, _, unlisted, preferred := modelPreferenceReworkHive(t, tc.unlistedRole, tc.preferredRole, fixAccessAllowed)
			hub.selectFixOnlyTask(preferred)
			modelPreferenceQueueFix(t, hub)
			if msg := hub.selectFixOnlyTask(unlisted); msg == nil || msg.Type != "task_unavailable" {
				t.Fatalf("the unlisted model was handed the rework, want it kept for the preferred model in another role")
			}
			wantHandedIssue(t, "the preferred model", hub.selectFixOnlyTask(preferred), 5)
		})
	}
}

// Nothing is kept for a relay that could not push the fix, nor for a reviewer.
func TestModelPreferenceReworkAcrossRolesIsBounded(t *testing.T) {
	t.Run("relay that cannot push", func(t *testing.T) {
		hub, _, unlisted, preferred := modelPreferenceReworkHive(t, rotationTestRole, "", fixAccessDenied)
		hub.selectFixOnlyTask(preferred)
		modelPreferenceQueueFix(t, hub)
		wantHandedIssue(t, "the unlisted model", hub.selectFixOnlyTask(unlisted), 5)
	})
	t.Run("reviewer", func(t *testing.T) {
		hub, s, unlisted, preferred := modelPreferenceReworkHive(t, rotationTestRole, "reviewer", fixAccessAllowed)
		s.deps.Config.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
		s.contributorRotationStore().Ask(rotationAsk{Role: "reviewer", Worker: relayRotationWorker(preferred), Login: "bob"}, time.Now())
		modelPreferenceQueueFix(t, hub)
		wantHandedIssue(t, "the unlisted model", hub.selectFixOnlyTask(unlisted), 5)
	})
}

// hivecommons/hive#27408: a returned pull request that only the role lane
// lists goes through the fix queue, so it is kept there for the relay with no
// role, and the asker goes on to the next one.
func TestModelPreferenceLaneReworkAcrossRoles(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	for _, rec := range s.stageStore.ByStage(stagelabels.ReturnedToContributor) {
		s.stageStore.SetReworkRequeue(rec.Key, stagelabels.ReworkRequeue{Head: rec.Record.NudgeHead, Count: fixRecoverMaxRequeues, At: laneReworkEntered, PushChecked: true})
	}
	unlisted := laneReworkScanner(hub, laneReworkAuthor)
	unlisted.model = unlistedModelForTest
	preferred := laneReworkScanner(hub, laneReworkOther)
	preferred.role, preferred.clankerAgent, preferred.model = "", false, preferredModelForTest
	s.contributorRotationStore().Ask(rotationAsk{Worker: relayRotationWorker(preferred), Login: laneReworkOther, Model: preferredModelForTest}, time.Now())

	msg := hub.selectTask(unlisted)
	if msg == nil || msg.Type != "task_assign" {
		t.Fatalf("with two returned pull requests the unlisted model got %+v, want one of them", msg)
	}
	wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), oneFixerPR+oneFixerOther-msg.Number)
}

// The role-work claim asks the same question.
func TestModelPreferenceReworkAcrossRolesREST(t *testing.T) {
	s, hub := laneReworkTestServer(t, nil)
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	s.deps.Config.Agents["operations"] = config.AgentConfig{Role: "operations", Enabled: true}
	preferred := laneReworkScanner(hub, laneReworkOther)
	preferred.role, preferred.model = "operations", preferredModelForTest
	s.contributorRotationStore().Ask(rotationAsk{Role: "operations", Worker: relayRotationWorker(preferred), Login: laneReworkOther, Model: preferredModelForTest}, time.Now())
	if code, body := oneFixerLaneClaim(t, s, oneFixerWorker, oneFixerPR); body["status"] != laneClaimStatusWithheld || body["withheld_reason"] != preferenceReason {
		t.Fatalf("claim = %d %v, want the pull request kept for the preferred model in another role", code, body["status"])
	}
}

// Whoever takes a pull request ends what other roles keep of its rework, and
// leaves a review of it alone.
func TestModelPreferenceReworkGrantEndsOtherRolesHolds(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	pr := rotationItem{Key: "myorg/repo1#40", Repo: "myorg/repo1", Source: rotationSourceRework}
	review := pr
	review.Source = rotationSourceReview
	kept := func(role string, item rotationItem) {
		r.laneLocked(role).reserved[item.Key] = &rotationReservation{item: item, login: "bob", at: now, until: now.Add(time.Minute), rank: 1}
	}
	kept(rotationTestRole, pr)
	kept("reviewer", review)
	r.Grant("", "carol-w1", "carol", pr, false, now)
	if n := len(r.lanes[rotationTestRole].reserved); n != 0 {
		t.Errorf("%d items still kept in the other role after the rework was taken, want 0", n)
	}
	if n := len(r.lanes["reviewer"].reserved); n != 1 {
		t.Errorf("%d reviews kept, want 1", n)
	}
}

// A rework kept in another role withholds an ask only while the contributor
// it is kept for still has a worker there the push probe counted able: a keep
// for a relay that could never push the fix keeps nothing (the asker's own
// role still asks its own lane, as before).
func TestModelPreferenceReworkKeepNeedsPushCapableWorker(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	rework := rotationItem{Key: "myorg/repo1#40", Repo: "myorg/repo1", Source: rotationSourceRework}
	lane := r.laneLocked(rotationTestRole)
	// The worker asked now, as Ask would have booked it: a worker whose last
	// ask is older than the bound is expired, and a keep for a contributor
	// with no worker left withholds nothing.
	lane.workers["bob-w1"] = &rotationWorker{login: "bob", at: now, rank: 0}
	lane.reserved[rework.Key] = &rotationReservation{item: rework, login: "bob", at: now, until: now.Add(time.Minute), rank: 0}
	ask := func(canPush map[string]bool) rotationVerdict {
		item := rework
		item.OtherRoles = []string{rotationTestRole}
		item.OtherWorkers = canPush
		cfg := rotationTestSettings
		cfg.AskerRank = 1
		return r.Decide("", "carol", item, cfg, now)
	}
	if v := ask(map[string]bool{}); v.Withheld {
		t.Errorf("the ask was withheld by a keep for a contributor with no push-capable worker: %+v", v)
	}
	if v := ask(map[string]bool{"bob-w1": true}); !v.Withheld || v.For != "bob" {
		t.Errorf("the ask was not withheld by a keep for a push-capable preferred worker: %+v", v)
	}
}

// A hand-out that never reaches the worker puts back the keeps its grant
// ended in other roles, for what is left of their bound.
func TestModelPreferenceReworkUndoRestoresOtherRolesKeeps(t *testing.T) {
	r := newContributorRotation("")
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	rework := rotationItem{Key: "myorg/repo1#40", Repo: "myorg/repo1", Source: rotationSourceRework}
	r.laneLocked(rotationTestRole).reserved[rework.Key] = &rotationReservation{item: rework, login: "bob", at: now, until: now.Add(time.Minute), rank: 1}
	g := r.Grant("", "carol-w1", "carol", rework, false, now)
	if n := len(r.lanes[rotationTestRole].reserved); n != 0 {
		t.Fatalf("%d items still kept in the other role after the rework was taken, want 0", n)
	}
	r.Undo(g)
	if res := r.lanes[rotationTestRole].reserved[rework.Key]; res == nil || res.login != "bob" {
		t.Errorf("the other role's keep was not put back: %+v", res)
	}
}
