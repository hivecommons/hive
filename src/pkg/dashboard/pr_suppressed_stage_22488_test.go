package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#22435 (2026-12-08): a person's PR the hive parked at 085
// for hive-signoff-attribution, whose stage label the write-back gate held
// back (needs-opt-in-label). The Activity monitor said waiting_on_you with
// a decision question; the Overview card said "No rule matched" with
// unexplained:stage_085_not_your_turn (hivecommons/hive#22488).

const gateHeld22488Reason = "needs-opt-in-label — #22435 carries none of hive-review; stage_label needs the label at L5"

func gateHeld22488PR(now time.Time) github.PullRequest {
	return github.PullRequest{
		Repo: "hivecommons/hive", Number: 22435, Title: "fix: something", Author: "clubanderson",
		Labels:    []string{"dco-signoff: yes", "approved", "size/XXL"},
		CreatedAt: now.Add(-6 * time.Hour), UpdatedAt: now.Add(-time.Hour),
	}
}

// The failing test the issue asks for: a status snapshot for a person's PR
// with no stage label on GitHub, whose record holds 085 with the gate's
// refusal, is now classified as writeback-suppressed (blocked) rather than
// Decide (needs-human). The write-back gate's refusal is a policy issue, not
// a human decision.
func TestGateHeldNeedsDecisionPRIsWritebackSuppressed(t *testing.T) {
	now := time.Now()
	cfg := &config.Config{Project: config.ProjectConfig{Org: "hivecommons", Repos: []string{"hive"}}}
	gov := governor.New(cfg.Governor, cfg.Agents, nil)
	srv := newTestServer()
	srv.contributorsDir = t.TempDir()
	store := stagelabels.NewStore("", time.Now)
	srv.stageStore = store
	hub := NewContributeWSHub(srv.logger, srv)

	key := stagelabels.Key("hivecommons/hive", 22435)
	store.Observe(key, stagelabels.NeedsDecision, "hive-signoff-attribution")
	store.NoteLabelsSuppressed(key, true, gateHeld22488Reason)

	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{gateHeld22488PR(now)}}}
	payload := BuildFrontendStatus(gov.GetState(), actionable, nil, cfg, nil, gov, nil, nil, nil, nil, WithContributeHub(hub))
	if len(payload.Repos) != 1 {
		t.Fatalf("repos = %d, want 1", len(payload.Repos))
	}
	// Ownership should NOT be "your turn" — it's a writeback gate issue, not a human decision
	if o := payload.Repos[0].Ownership[ownershipKey(ownershipKindPR, 22435)]; o.YourTurn || o.ReasonCode != "writeback_suppressed" {
		t.Fatalf("ownership = %+v, want not your turn, writeback_suppressed", o)
	}
	srv.UpdateStatus(payload)

	in := srv.overviewCardInputs(now)
	srv.statusMu.RLock()
	res := overviewCardClassify(srv.status, in)
	srv.statusMu.RUnlock()
	band, ok := res.band(ownershipKindPR, "hivecommons/hive", 22435)
	if !ok {
		t.Fatal("the card did not classify #22435")
	}
	// Should be writeback-suppressed (blocked), not Decide (your turn)
	if band.Key != cardBandWritebackSuppressed || band.Group != cardGroupBlocked {
		t.Fatalf("card = %+v, want WritebackSuppressed in Blocked", band)
	}
	// Reason should contain the specific writeback gate refusal reason
	if !strings.Contains(band.Reason, "needs-opt-in-label") {
		t.Fatalf("reason = %q, want the gate's refusal reason", band.Reason)
	}
}

// The card's guarantee: a gate-held 085 is writeback-suppressed (blocked)
// rather than Decide (needs-human). The write-back gate's refusal is a
// policy issue, not a human decision.
func TestDecidePRCardGateHeldNeedsDecision(t *testing.T) {
	pr := cardPR(22435, "clubanderson", "dco-signoff: yes", "approved", "size/XXL")
	facts := cardStageFacts{Stage: stagelabels.NeedsDecision, Reason: "hive-signoff-attribution", EnteredAt: cardTestNow.Add(-time.Hour), LabelsSuppressed: true, LabelsSuppressedReason: "needs-opt-in-label — #22435 carries none of hive-review; stage_label needs the label at L5"}

	got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(cardStageStash(22435, facts)))
	if got.Key != cardBandWritebackSuppressed || got.Group != cardGroupBlocked || got.ReasonCode != "stage:085:writeback_suppressed" {
		t.Fatalf("unstamped row, suppressed facts: %+v, want WritebackSuppressed stage:085:writeback_suppressed", got)
	}
	if !strings.Contains(got.Reason, "needs-opt-in-label") {
		t.Fatalf("reason = %q, want the gate's refusal reason", got.Reason)
	}

	// The stamp alone (the snapshot read the record) places it too.
	stamped := withSuppressedStage(pr, stagelabels.NeedsDecision.Label())
	got = decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: stamped, suppressedStage: stagelabels.NeedsDecision.Label()}, cardTestInputs(nil))
	if got.Key != cardBandWritebackSuppressed {
		t.Fatalf("stamped row: %+v, want WritebackSuppressed", got)
	}

	// A record whose label landed (no gate refusal) is not a held-back
	// stage: the row keeps its old placement.
	landed := facts
	landed.LabelsSuppressed = false
	got = decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(cardStageStash(22435, landed)))
	if got.ReasonCode == "stage:085:writeback_suppressed" {
		t.Fatalf("no gate refusal: %+v, want no held-back WritebackSuppressed", got)
	}
}

// The stamp reads the record keyed as the card's stage facts are: a PR row
// naming its repository by short name, or held by pointer, is stamped too.
func TestAttachSuppressedStagesKeysLikeTheCard(t *testing.T) {
	now := time.Now()
	store := stagelabels.NewStore("", time.Now)
	key := stagelabels.Key("hivecommons/hive", 22435)
	store.Observe(key, stagelabels.NeedsDecision, "hive-signoff-attribution")
	store.NoteLabelsSuppressed(key, true, gateHeld22488Reason)

	short := gateHeld22488PR(now)
	short.Repo = "hive"
	ptr := &FrontendPR{PullRequest: gateHeld22488PR(now)}
	repos := []FrontendRepo{{Name: "hive", Full: "hivecommons/hive", OpenPrs: []any{FrontendPR{PullRequest: short}}, HeldPrs: []any{ptr}}}
	attachSuppressedStages(repos, store)

	if fp := repos[0].OpenPrs[0].(FrontendPR); fp.SuppressedStage != stagelabels.NeedsDecision.Label() {
		t.Fatalf("short-named row stamped %q, want the recorded 085", fp.SuppressedStage)
	}
	held, ok := repos[0].HeldPrs[0].(*FrontendPR)
	if !ok || held.SuppressedStage != stagelabels.NeedsDecision.Label() {
		t.Fatalf("pointer row = %#v, want the recorded 085", repos[0].HeldPrs[0])
	}
	if ptr.SuppressedStage != "" {
		t.Fatal("the stamp mutated the pointer the snapshot was built with")
	}
}

// A webhook re-read patches the published snapshot between publishes. A
// PR the gate held back after the last publish reads its stage on that
// patch, and the snapshot handed out earlier keeps its lists.
func TestWebhookPatchRestampsSuppressedStage(t *testing.T) {
	now := time.Now().UTC()
	srv := newTestServer()
	store := stagelabels.NewStore("", time.Now)
	srv.stageStore = store
	pr := gateHeld22488PR(now)
	before := &StatusPayload{Repos: []FrontendRepo{{Name: "hive", Full: "hivecommons/hive", OpenPrs: []any{FrontendPR{PullRequest: pr}}}}}
	srv.statusMu.Lock()
	srv.status = before
	srv.statusMu.Unlock()

	key := stagelabels.Key("hivecommons/hive", 22435)
	store.Observe(key, stagelabels.NeedsDecision, "hive-signoff-attribution")
	store.NoteLabelsSuppressed(key, true, gateHeld22488Reason)

	srv.applyWebhookItemSnapshots([]github.WebhookItemSnapshot{{
		Repo: "hivecommons/hive", Number: 22435, IsPR: true, State: "open", Title: pr.Title, Author: pr.Author,
		Labels: pr.Labels, HeadSHA: "abc123", UpdatedAt: now, FetchedAt: now,
	}})

	srv.statusMu.RLock()
	after := srv.status
	srv.statusMu.RUnlock()
	fp, ok := after.Repos[0].OpenPrs[0].(FrontendPR)
	if !ok || fp.SuppressedStage != stagelabels.NeedsDecision.Label() || !strings.Contains(fp.SuppressedStageReason, "needs-opt-in-label") {
		t.Fatalf("patched row = %#v, want the recorded 085 and the gate's reason", after.Repos[0].OpenPrs[0])
	}
	if old := before.Repos[0].OpenPrs[0].(FrontendPR); old.SuppressedStage != "" {
		t.Fatalf("the earlier snapshot was mutated: %q", old.SuppressedStage)
	}
}
