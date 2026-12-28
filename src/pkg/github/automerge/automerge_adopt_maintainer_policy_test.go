package automerge

import (
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// governor.labels.stage.adoption.maintainer_policy (hivecommons/hive#14524):
// hive's own hosted spoke left PR #14524 — a maintainer's clanker PR, nudged
// twice, its hive gone 26h — at 072 every cycle with "author maintains the
// repository; not adopting". Owner decision: clanker PRs are adoptable on
// disconnect regardless of the owner's repo role (default adopt); ask and
// never remain opt-outs.

const maintainerLabels072 = "stage/072-returned-to-contributor"

func maintainerPolicyWith(policy string) StageLabelPolicy {
	p := adoptPolicy()
	p.AdoptInPlace = true
	p.AdoptionMaintainerPolicy = policy
	return p
}

func TestMaintainerPolicyDefaultsToAdopt(t *testing.T) {
	for in, want := range map[string]string{
		"": config.AdoptionMaintainerPolicyAdopt, "adopt": config.AdoptionMaintainerPolicyAdopt,
		" Ask ": config.AdoptionMaintainerPolicyAsk, "NEVER": config.AdoptionMaintainerPolicyNever,
		"bogus": config.AdoptionMaintainerPolicyAdopt,
	} {
		if got := (StageLabelPolicy{AdoptionMaintainerPolicy: in}).maintainerPolicy(); got != want {
			t.Errorf("maintainerPolicy(%q) = %q, want %q", in, got, want)
		}
	}
}

// adopt (the default): the author's role is never read and a maintainer's
// clanker PR is adopted on the same clock as any contributor's.
func TestMaintainerPolicyAdoptTakesMaintainerPR(t *testing.T) {
	for _, policy := range []string{"", config.AdoptionMaintainerPolicyAdopt} {
		t.Run("policy="+policy, func(t *testing.T) {
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(policy))
			defer done()
			h.adopt.permissions = map[string]string{"mallory": "admin"}
			h.adopt.allowMaintainerEdits(7, true)
			h.observe(adoptPR(7, "aaa"), "check-failing:unit")
			h.clock.advance(2 * time.Hour)
			h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
			rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
			if !rec.AdoptedInPlace() || rec.AdoptReason != AdoptReasonOffline {
				t.Fatalf("maintainer's clanker PR not adopted under policy %q: %+v", policy, rec)
			}
			if h.adopt.permissionReads != 0 {
				t.Fatalf("permission read %d times; adopt must not consult the role", h.adopt.permissionReads)
			}
			if rec.AdoptionBlocked("aaa") != "" {
				t.Fatalf("adopted record still marked blocked: %+v", rec)
			}
		})
	}
}

// adopt never loosens the human-author rule: a PR without author/clanker
// is still not adopted.
func TestMaintainerPolicyAdoptKeepsHumanRule(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(config.AdoptionMaintainerPolicyAdopt))
	defer done()
	h.adopt.permissions = map[string]string{"mallory": "admin"}
	h.adopt.allowMaintainerEdits(7, true)
	// No relay trailer and no registered presence: a person's own PR.
	h.sink.presence = &ContributorPresence{}
	human := func(labels ...string) *gh.PullRequest {
		pr := adoptPR(7, "aaa", labels...)
		pr.Body = gh.Ptr("Fixes the widget.\n")
		return pr
	}
	h.observe(human(), "check-failing:unit")
	h.clock.advance(3 * time.Hour)
	h.observe(human("stage/071-needs-author", "role/contributor", "author/human"), "check-failing:unit")
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if rec.AdoptedHead != "" || rec.NudgeCount != 0 || len(adoptionComments(h.api)) != 0 {
		t.Fatalf("human-authored PR adopted: %+v", rec)
	}
}

// adopt also keeps an existing maintainer adoption: the release-on-role
// paths only fire under never.
func TestMaintainerPolicyAdoptKeepsLiveAdoption(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(config.AdoptionMaintainerPolicyAdopt))
	defer done()
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
	h.adopt.permissions = map[string]string{"mallory": "admin"}
	h.clock.advance(maintainerPermTTL + time.Minute)
	h.observe(adoptPR(7, "aaa", "stage/074-adopted-by-hive", "role/contributor", "author/clanker"), "check-failing:unit")
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if !rec.AdoptedInPlace() {
		t.Fatalf("maintainer's adoption released under adopt: %+v", rec)
	}
}

// ask: a maintainer's due adoption is held and recorded as blocked
// (author-is-maintainer) for the tracker; the owner's Adopt — the
// adoption/supersede request label — lifts the hold on the next pass.
func TestMaintainerPolicyAskHoldsThenOwnerAdopts(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk))
	defer done()
	h.adopt.permissions = map[string]string{"mallory": "maintain"}
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	key := stageKey("acme", "widget", 7)
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AdoptedHead != "" || len(adoptionComments(h.api)) != 0 {
		t.Fatalf("ask adopted on its own: %+v", rec)
	}
	if got := rec.AdoptionBlocked("aaa"); got != stagelabels.AdoptBlockedAuthorMaintainer {
		t.Fatalf("blocked reason = %q, want %q (%+v)", got, stagelabels.AdoptBlockedAuthorMaintainer, rec)
	}
	if rec.AdoptBlockedAt.IsZero() || rec.AdoptionBlocked("bbb") != "" {
		t.Fatalf("blocked stamp: %+v", rec)
	}
	// A non-maintainer under ask is adopted as usual.
	h.adopt.permissions = map[string]string{"mallory": "write"}
	h.clock.advance(maintainerPermTTL + time.Minute)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ = h.e.stageStoreOrShared().Get(key); !rec.AdoptedInPlace() {
		t.Fatalf("write-level author not adopted under ask: %+v", rec)
	}
}

func TestMaintainerPolicyAskOwnerRequestLiftsHold(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk))
	defer done()
	h.adopt.permissions = map[string]string{"mallory": "admin"}
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	key := stageKey("acme", "widget", 7)
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
	if rec, _ := h.e.stageStoreOrShared().Get(key); rec.AdoptionBlocked("aaa") == "" {
		t.Fatalf("setup: not held: %+v", rec)
	}
	// The owner clicks Adopt: the dashboard sets adoption/supersede.
	h.clock.advance(time.Minute)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker", delegatedecision.LabelAdoptSupersede), "check-failing:unit")
	rec, _ := h.e.stageStoreOrShared().Get(key)
	if rec.AdoptedHead != "aaa" {
		t.Fatalf("owner's Adopt did not adopt: %+v", rec)
	}
	if rec.AdoptionBlocked("aaa") != "" {
		t.Fatalf("blocked mark survived the adoption: %+v", rec)
	}
	// And the adoption is kept on later passes (only never releases).
	h.clock.advance(maintainerPermTTL + time.Minute)
	h.observe(adoptPR(7, "aaa", "stage/074-adopted-by-hive", "role/contributor", "author/clanker", delegatedecision.LabelAdoptSupersede), "check-failing:unit")
	if rec, _ = h.e.stageStoreOrShared().Get(key); rec.AdoptedHead != "aaa" {
		t.Fatalf("owner-requested adoption released under ask: %+v", rec)
	}
}

// never: the pre-#14524 rule, held and released; the tracker sees no
// owner action (no blocked mark is written, the policy is not ask).
func TestMaintainerPolicyNeverHoldsWithoutAsking(t *testing.T) {
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(config.AdoptionMaintainerPolicyNever))
	defer done()
	h.adopt.permissions = map[string]string{"mallory": "admin"}
	h.adopt.allowMaintainerEdits(7, true)
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	h.clock.advance(2 * time.Hour)
	h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker", delegatedecision.LabelAdoptSupersede), "check-failing:unit")
	rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
	if rec.AdoptedHead != "" {
		t.Fatalf("never adopted a maintainer (even on request): %+v", rec)
	}
	if got := rec.AdoptionBlocked("aaa"); got != stagelabels.AdoptBlockedAuthorMaintainer {
		t.Fatalf("never should still record why for the row: %q (%+v)", got, rec)
	}
}

// ask is "tell me first", not "wait for me forever" (hivecommons/hive#27329):
// the question gets the wait the author got, and then the hive adopts. An
// answer, or a hold recorded under never, starts no such clock.
func TestMaintainerPolicyAskAdoptsWhenUnanswered(t *testing.T) {
	for _, tc := range []struct {
		name    string
		before  string // the policy the first due pass runs under
		answer  func(*stagelabels.Store, string, time.Time)
		adopted bool
	}{
		{name: "unanswered", before: config.AdoptionMaintainerPolicyAsk, adopted: true},
		{name: "released to the fix queue", before: config.AdoptionMaintainerPolicyAsk, answer: func(s *stagelabels.Store, key string, _ time.Time) { s.AnswerAdoptionAsk(key) }},
		{name: "rerouted", before: config.AdoptionMaintainerPolicyAsk, answer: func(s *stagelabels.Store, key string, now time.Time) {
			s.NoteReroute(key, "aaa", "zoe", "owner", "", now)
		}},
		{name: "held under never, not asked yet", before: config.AdoptionMaintainerPolicyNever},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := tc.before
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(policy))
			defer done()
			h.e.stageLabelPolicy = func() StageLabelPolicy { return maintainerPolicyWith(policy) }
			h.adopt.permissions = map[string]string{"mallory": "admin"}
			h.adopt.allowMaintainerEdits(7, true)
			key, store := stageKey("acme", "widget", 7), h.e.stageStoreOrShared()
			pass := func(after time.Duration) stagelabels.Record {
				h.clock.advance(after)
				h.observe(adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker"), "check-failing:unit")
				rec, _ := store.Get(key)
				return rec
			}
			h.observe(adoptPR(7, "aaa"), "check-failing:unit")
			if rec := pass(2 * time.Hour); rec.AdoptionBlocked("aaa") != stagelabels.AdoptBlockedAuthorMaintainer {
				t.Fatalf("setup: not held: %+v", rec)
			}
			policy = config.AdoptionMaintainerPolicyAsk
			if tc.answer != nil {
				tc.answer(store, key, h.clock.now().Add(time.Minute))
			}
			if rec := pass(defaultAdoptAfterOffline - time.Minute); rec.AdoptedHead != "" {
				t.Fatalf("adopted before the question's wait ran out: %+v", rec)
			}
			if rec := pass(2 * time.Minute); (rec.AdoptedHead == "aaa") != tc.adopted {
				t.Fatalf("adopted head %q, want adopted=%v: %+v", rec.AdoptedHead, tc.adopted, rec)
			}
		})
	}
}

func adoptionAskComments(api *stageAPI) []string {
	var out []string
	for _, c := range api.comments {
		if strings.HasPrefix(c, AdoptionAskMarker) {
			out = append(out, c)
		}
	}
	return out
}

// The question is put on the pull request once per head, naming the takeover
// time, and its clock starts only when the comment landed
// (hivecommons/hive#27329).
func TestMaintainerPolicyAskTellsTheOwnerOncePerHead(t *testing.T) {
	policy := config.AdoptionMaintainerPolicyAsk
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, maintainerPolicyWith(policy))
	defer done()
	h.e.stageLabelPolicy = func() StageLabelPolicy { return maintainerPolicyWith(policy) }
	h.api.statefulComments = true
	h.adopt.permissions = map[string]string{"mallory": "admin"}
	h.adopt.allowMaintainerEdits(7, true)
	h.sink.presence = &ContributorPresence{Registered: true, Online: false}
	key := stageKey("acme", "widget", 7)
	pass := func(after time.Duration) stagelabels.Record {
		h.clock.advance(after)
		pr := adoptPR(7, "aaa", maintainerLabels072, "role/contributor", "author/clanker")
		h.e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, "check-failing:unit", false, nil)
		h.e.noteStageRole("acme", "widget", 7, stagelabels.RoleContributor)
		// A comment that fails to post is this pass's error, not the test's.
		_, _ = h.e.ApplyStageLabels(t.Context())
		rec, _ := h.e.stageStoreOrShared().Get(key)
		return rec
	}
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")

	h.api.failComments, h.api.failCommentsOn = 1, AdoptionAskMarker
	if rec := pass(2 * time.Hour); rec.AdoptAskedHead != "" || len(adoptionAskComments(h.api)) != 0 {
		t.Fatalf("clock started on a question nobody was told: %+v", rec)
	}
	rec := pass(defaultAdoptAfterOffline + time.Minute)
	asks := adoptionAskComments(h.api)
	if rec.AdoptedHead != "" || rec.AdoptAskedHead != "aaa" || len(asks) != 1 {
		t.Fatalf("question not put on the retry: %+v, comments %v", rec, asks)
	}
	if at := h.clock.now().Add(defaultAdoptAfterOffline).UTC().Format(markerHistoryTimeLayout); !strings.Contains(asks[0], at) || !strings.Contains(asks[0], "@mallory") {
		t.Fatalf("question does not tell @mallory the takeover time %s:\n%s", at, asks[0])
	}
	if pass(time.Minute); len(adoptionAskComments(h.api)) != 1 {
		t.Fatalf("question repeated on the same head: %v", h.api.comments)
	}

	// Switched to never and back, the clock restarts: the comment is edited
	// to the new time instead of being posted again.
	policy = config.AdoptionMaintainerPolicyNever
	if rec := pass(time.Minute); rec.AdoptAskedHead != "" {
		t.Fatalf("question kept under never: %+v", rec)
	}
	policy = config.AdoptionMaintainerPolicyAsk
	for _, c := range h.api.posted[7] {
		if body, _ := c["body"].(string); strings.HasPrefix(body, AdoptionAskMarker) {
			h.adopt.issueComments = map[int][]map[string]any{7: {c}}
		}
	}
	pass(time.Minute)
	at := h.clock.now().Add(defaultAdoptAfterOffline).UTC().Format(markerHistoryTimeLayout)
	if n := len(h.api.commentEdits); len(adoptionAskComments(h.api)) != 1 || n == 0 || !strings.Contains(h.api.commentEdits[n-1], at) {
		t.Fatalf("question not moved to %s: comments %v, edits %v", at, h.api.comments, h.api.commentEdits)
	}
}

// askHarness is a maintainer's due adoption under maintainer_policy: ask with
// its question just put. pass observes the same head again after the wait.
func askHarness(t *testing.T, policy StageLabelPolicy, presence *ContributorPresence) (*adoptHarness, func(time.Duration, ...string) stagelabels.Record) {
	t.Helper()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, policy)
	t.Cleanup(done)
	h.adopt.permissions = map[string]string{"mallory": "admin"}
	h.adopt.allowMaintainerEdits(7, true)
	h.sink.presence = presence
	pass := func(after time.Duration, extra ...string) stagelabels.Record {
		h.clock.advance(after)
		labels := append([]string{maintainerLabels072, "role/contributor", "author/clanker"}, extra...)
		h.observe(adoptPR(7, "aaa", labels...), "check-failing:unit")
		rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
		return rec
	}
	h.observe(adoptPR(7, "aaa"), "check-failing:unit")
	if rec := pass(2 * time.Hour); rec.AdoptAskedHead != "aaa" || rec.AdoptedHead != "" {
		t.Fatalf("setup: not asked: %+v", rec)
	}
	return h, pass
}

// hivecommons/hive#27407: `hold` stops the takeover before and after the
// deadline, for as long as the label is on.
func TestMaintainerPolicyAskHoldBlocksTheDeadline(t *testing.T) {
	_, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), nil)
	for _, after := range []time.Duration{time.Minute, 3 * time.Hour} {
		if rec := pass(after, "hold"); rec.AdoptedHead != "" {
			t.Fatalf("adopted over hold after %s: %+v", after, rec)
		}
	}
	if rec := pass(time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted once the hold came off past the deadline: %+v", rec)
	}
}

// An online author's question stays open for the online grace, not the
// shorter offline wait.
func TestMaintainerPolicyAskGivesAnOnlineAuthorTheOnlineWait(t *testing.T) {
	_, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), &ContributorPresence{Registered: true, Online: true})
	if rec := pass(2*time.Hour - time.Minute); rec.AdoptedHead != "" {
		t.Fatalf("adopted before the online wait ran out: %+v", rec)
	}
	if rec := pass(2 * time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted after the online wait: %+v", rec)
	}
}

// Past the deadline, an unreadable permission defers instead of adopting.
func TestMaintainerPolicyAskDefersOnUnreadablePermission(t *testing.T) {
	h, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), nil)
	h.adopt.failPermission = true
	if rec := pass(maintainerPermTTL + 3*time.Hour); rec.AdoptedHead != "" {
		t.Fatalf("adopted on an unreadable permission: %+v", rec)
	}
	h.adopt.failPermission = false
	if rec := pass(time.Minute); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted after the read recovered: %+v", rec)
	}
}

// adoption.ask_wait replaces the author's waits with its own deadline, and
// "0" removes the deadline (hivecommons/hive#27407).
func TestMaintainerPolicyAskWait(t *testing.T) {
	policy := maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk)
	policy.AdoptAskWait = 24 * time.Hour
	h, pass := askHarness(t, policy, nil)
	at := h.clock.now().Add(24 * time.Hour).UTC().Format(markerHistoryTimeLayout)
	if asks := adoptionAskComments(h.api); len(asks) != 1 || !strings.Contains(asks[0], at) {
		t.Fatalf("question does not name %s: %v", at, asks)
	}
	if rec := pass(23 * time.Hour); rec.AdoptedHead != "" {
		t.Fatalf("adopted before ask_wait ran out: %+v", rec)
	}
	if rec := pass(2 * time.Hour); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted after ask_wait: %+v", rec)
	}

	policy.AdoptAskWait = config.AdoptionAskWaitForever
	h, pass = askHarness(t, policy, nil)
	if asks := adoptionAskComments(h.api); len(asks) != 1 || !strings.Contains(asks[0], "waits for your answer") {
		t.Fatalf("question promises a deadline: %v", asks)
	}
	if rec := pass(30 * 24 * time.Hour); rec.AdoptedHead != "" {
		t.Fatalf("adopted with no deadline: %+v", rec)
	}
}

func TestAdoptionAskWaitSetting(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": 0, "soon": 0, "-1h": 0, "24h": 24 * time.Hour, "0": config.AdoptionAskWaitForever, " 0s ": config.AdoptionAskWaitForever,
	} {
		if got := (config.StageAdoptionConfig{AskWait: in}).EffectiveAskWait(); got != want {
			t.Errorf("EffectiveAskWait(%q) = %s, want %s", in, got, want)
		}
	}
}

// labeledBy is one timeline event: login applied label.
func labeledBy(login, label string) map[string]any {
	return map[string]any{"event": "labeled", "label": map[string]string{"name": label},
		"actor": map[string]string{"login": login}, "created_at": "2026-10-16T11:00:00Z"}
}

// hivecommons/hive#27407: a park label a person applied — `needs-human` or a
// `do-not-merge/*` other than prow's draft mirror — stops the takeover the
// way `hold` does, before and after the deadline, for as long as it is on.
func TestMaintainerPolicyAskPersonParkLabelBlocksTheDeadline(t *testing.T) {
	for _, label := range []string{"needs-human", "do-not-merge/review"} {
		h, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), nil)
		h.adopt.labelEvents = map[int][]map[string]any{7: {labeledBy("mallory", label)}}
		for _, after := range []time.Duration{time.Minute, 3 * time.Hour} {
			if rec := pass(after, label); rec.AdoptedHead != "" {
				t.Fatalf("%s: adopted over a person's park label after %s: %+v", label, after, rec)
			}
		}
		if rec := pass(time.Minute); rec.AdoptedHead != "aaa" {
			t.Fatalf("%s: not adopted once the label came off past the deadline: %+v", label, rec)
		}
	}
}

// The hive's own park label does not block: the hive applies `needs-human`
// itself when it parks an item, so only the applier tells a person's park
// from its own (hivecommons/hive#27407).
func TestMaintainerPolicyAskHiveParkLabelDoesNotBlock(t *testing.T) {
	h, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), nil)
	h.adopt.labelEvents = map[int][]map[string]any{7: {labeledBy(testHiveAppBotLogin, "needs-human")}}
	if rec := pass(3*time.Hour, "needs-human"); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted over the hive's own park label: %+v", rec)
	}
}

// prow's `do-not-merge/work-in-progress` mirror of the draft bit never
// blocks an adoption, whoever applied it (hivecommons/hive#27407).
func TestMaintainerPolicyAskWIPMirrorDoesNotBlock(t *testing.T) {
	h, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), nil)
	h.adopt.labelEvents = map[int][]map[string]any{7: {labeledBy("mallory", "do-not-merge/work-in-progress")}}
	if rec := pass(3*time.Hour, "do-not-merge/work-in-progress"); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted over the draft mirror: %+v", rec)
	}
}

// Past the deadline, a park label whose applier cannot be read defers the
// adoption instead of guessing (hivecommons/hive#27407).
func TestMaintainerPolicyAskDefersOnUnreadableParkLabelTimeline(t *testing.T) {
	h, pass := askHarness(t, maintainerPolicyWith(config.AdoptionMaintainerPolicyAsk), nil)
	h.adopt.failTimeline = true
	if rec := pass(3*time.Hour, "needs-human"); rec.AdoptedHead != "" {
		t.Fatalf("adopted without reading who applied the park label: %+v", rec)
	}
	h.adopt.failTimeline = false
	h.adopt.labelEvents = map[int][]map[string]any{7: {labeledBy(testHiveAppBotLogin, "needs-human")}}
	if rec := pass(time.Minute, "needs-human"); rec.AdoptedHead != "aaa" {
		t.Fatalf("not adopted after the timeline read recovered: %+v", rec)
	}
}
