package dashboard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// rotationTestOverride points the rotation ledger at a fresh temp file so a
// test's server never reads or writes a live hive's rotation state. Returns
// the restore func.
func rotationTestOverride(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "contributor-rotation.json")
	orig := contributorRotationPath
	contributorRotationPath = path
	t.Cleanup(func() { contributorRotationPath = orig })
	return path
}

// enableContributorRotation turns the round-robin back on for a server built
// by the shared fixtures, which default it off (see covK2Hub): the rotation's
// own tests run against the shipped production default.
func enableContributorRotation(t *testing.T, s *Server) {
	t.Helper()
	on := true
	s.deps.Config.Hub.ContributorRotationEnabled = &on
}

// newRotationTestStore builds an in-memory store with no durable ledger.
func newRotationTestStore() *contributorRotationStore {
	return newContributorRotationStore("")
}

func TestContributorRotationEntitledIsLeastRecentlyGiven(t *testing.T) {
	st := newRotationTestStore()
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	participants := []string{"alice", "bob", "carol"}

	// Nobody has been given anything: the turn is the first login in the
	// deterministic (sorted) order.
	if got := st.Entitled(participants, time.Minute, base); got != "alice" {
		t.Fatalf("Entitled with no grants = %q, want alice", got)
	}
	// A grant moves the login to the back of the rotation.
	st.RecordGrant("alice", base.Add(time.Second))
	if got := st.Entitled(participants, time.Minute, base.Add(2*time.Second)); got != "bob" {
		t.Fatalf("Entitled after alice's grant = %q, want bob", got)
	}
	st.RecordGrant("bob", base.Add(2*time.Second))
	if got := st.Entitled(participants, time.Minute, base.Add(3*time.Second)); got != "carol" {
		t.Fatalf("Entitled after bob's grant = %q, want carol", got)
	}
	st.RecordGrant("carol", base.Add(3*time.Second))
	// The rotation wraps: alice's grant is now the oldest.
	if got := st.Entitled(participants, time.Minute, base.Add(4*time.Second)); got != "alice" {
		t.Fatalf("Entitled after every grant = %q, want alice (wrapped)", got)
	}
	// Logins are keyed case-insensitively: a grant to "Alice" is alice's.
	st.RecordGrant("Alice", base.Add(5*time.Second))
	records := st.RotationRecords()
	if records["alice"].Given != 2 {
		t.Fatalf("alice grant count = %d, want 2 (case-insensitive keys)", records["alice"].Given)
	}
}

func TestContributorRotationTurnPassesAfterBound(t *testing.T) {
	st := newRotationTestStore()
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	participants := []string{"alice", "bob"}

	offered := st.NoteTurnOffered("alice", base)
	if !offered.Equal(base) {
		t.Fatalf("first offer = %v, want %v", offered, base)
	}
	// Inside the bound the turn is still alice's.
	if got := st.Entitled(participants, time.Minute, base.Add(30*time.Second)); got != "alice" {
		t.Fatalf("Entitled inside the bound = %q, want alice", got)
	}
	// A later refusal must not extend the bound: it runs from the FIRST
	// offer.
	if again := st.NoteTurnOffered("alice", base.Add(50*time.Second)); !again.Equal(base) {
		t.Fatalf("second offer = %v, want the first offer %v", again, base)
	}
	// Past the bound the turn passes to the next participant...
	if got := st.Entitled(participants, time.Minute, base.Add(61*time.Second)); got != "bob" {
		t.Fatalf("Entitled past the bound = %q, want bob", got)
	}
	// ...and the passed login went to the back without a grant counted.
	records := st.RotationRecords()
	if records["alice"].Given != 0 {
		t.Fatalf("passed turn counted a grant: given = %d, want 0", records["alice"].Given)
	}
	// A lone participant's turn never passes to nobody.
	if got := st.Entitled([]string{"solo"}, time.Minute, base.Add(time.Hour)); got != "solo" {
		t.Fatalf("Entitled for a lone participant = %q, want solo", got)
	}
}

func TestContributorRotationGrantClearsTurnOffer(t *testing.T) {
	st := newRotationTestStore()
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	st.NoteTurnOffered("alice", base)
	st.RecordGrant("alice", base.Add(time.Second))
	if got := st.Entitled([]string{"alice", "bob"}, time.Nanosecond, base.Add(2*time.Second)); got != "alice" {
		t.Fatalf("Entitled after the offered login's own grant = %q, want alice", got)
	}
}

func TestContributorRotationContinuityHolder(t *testing.T) {
	st := newRotationTestStore()
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	window := 15 * time.Minute
	st.NoteWorked("org/repo#12", "alice", base)

	// Inside the window: the login that last worked the item.
	if got := st.ContinuityHolder("org/repo#12", "bob", window, base.Add(10*time.Minute)); got != "alice" {
		t.Fatalf("ContinuityHolder inside window = %q, want alice", got)
	}
	// Outside the window: the preference falls back to the author.
	if got := st.ContinuityHolder("org/repo#12", "bob", window, base.Add(20*time.Minute)); got != "bob" {
		t.Fatalf("ContinuityHolder outside window = %q, want the author bob", got)
	}
	// No worked record: the author, normalized.
	if got := st.ContinuityHolder("org/repo#13", "Carol", window, base); got != "carol" {
		t.Fatalf("ContinuityHolder with no record = %q, want carol", got)
	}
}

func TestContributorRotationPersistsAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contributor-rotation.json")
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	st := newContributorRotationStore(path)
	st.RecordGrant("alice", base)
	st.NoteTurnOffered("bob", base.Add(time.Second))
	st.NoteWorked("org/repo#12", "carol", base.Add(2*time.Second))

	reloaded := newContributorRotationStore(path)
	records := reloaded.RotationRecords()
	if records["alice"].Given != 1 || !records["alice"].LastGivenAt.Equal(base) {
		t.Fatalf("reloaded alice record = %+v, want given 1 at %v", records["alice"], base)
	}
	if got := reloaded.Entitled([]string{"alice", "bob"}, time.Minute, base.Add(3*time.Second)); got != "bob" {
		t.Fatalf("reloaded Entitled = %q, want bob", got)
	}
	if got := reloaded.ContinuityHolder("org/repo#12", "", time.Minute, base.Add(3*time.Second)); got != "carol" {
		t.Fatalf("reloaded ContinuityHolder = %q, want carol", got)
	}
}

func TestContributorRotationConfigDefaults(t *testing.T) {
	// The rotation ships ON: an absent pointer is true.
	var unset config.HubConfig
	if !unset.IsContributorRotationEnabled() {
		t.Fatal("rotation default = off, want on")
	}
	off := false
	if (config.HubConfig{ContributorRotationEnabled: &off}).IsContributorRotationEnabled() {
		t.Fatal("explicit false did not disable the rotation")
	}
	// The named settings resolve to their defaults and never below their
	// floors.
	if got := unset.ContributorRotationReworkWindow(); got != 15*time.Minute {
		t.Fatalf("rework window default = %v, want 15m", got)
	}
	if got := unset.ContributorRotationTurnPass(); got != 2*time.Minute {
		t.Fatalf("turn-pass default = %v, want 2m", got)
	}
	low := config.HubConfig{ContributorRotationReworkWindowS: 5, ContributorRotationTurnPassS: 1}
	if got := low.ContributorRotationReworkWindow(); got != time.Duration(config.MinContributorRotationReworkWindowS)*time.Second {
		t.Fatalf("rework window floor = %v", got)
	}
	if got := low.ContributorRotationTurnPass(); got != time.Duration(config.MinContributorRotationTurnPassS)*time.Second {
		t.Fatalf("turn-pass floor = %v", got)
	}
}

// rotationGateTestHub builds a hub whose rotation runs against a fresh temp
// ledger, with one idle live connection per login so each is a participant.
func rotationGateTestHub(t *testing.T) (*ContributeWSHub, *Server, *contributorRotationStore) {
	t.Helper()
	rotationTestOverride(t)
	hub, s := clankerTestHub(t)
	enableContributorRotation(t, s)
	now := time.Now()
	hub.mu.Lock()
	hub.connections["gate-alice"] = &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"},
		lastPong: now,
	}
	hub.connections["gate-bob"] = &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "bob", TrustTier: "contributor"},
		lastPong: now,
	}
	hub.mu.Unlock()
	return hub, s, s.contributorRotation()
}

func TestRotationTurnGateDefersToEntitledContributor(t *testing.T) {
	hub, _, st := rotationGateTestHub(t)
	asking := hub.connections["gate-alice"]
	base := time.Now()

	// alice was handed work a moment ago; bob never was: bob's turn.
	st.RecordGrant("alice", base.Add(-time.Second))
	pass := &selectPassState{}
	msg := hub.rotationTurnGate(asking, pass)
	if msg == nil {
		t.Fatal("gate allowed alice while bob was entitled")
	}
	if msg.Type != "task_unavailable" || msg.Reason != taskUnavailableRotationTurn {
		t.Fatalf("gate message = %s/%s, want task_unavailable/%s", msg.Type, msg.Reason, taskUnavailableRotationTurn)
	}
	if !strings.Contains(msg.Message, "bob") {
		t.Fatalf("gate message does not name the turn holder: %q", msg.Message)
	}
	if pass.rotationTaken {
		t.Fatal("a refused pass must not mark the turn taken")
	}
	// The refusal recorded bob's turn offer.
	records := st.RotationRecords()
	if records["bob"].TurnOfferedAt.IsZero() {
		t.Fatal("refusal did not record the entitled login's turn offer")
	}

	// bob's untaken turn passes (a near-zero bound makes it immediate):
	// alice is next, and the same gate now allows her.
	st.Entitled([]string{"alice", "bob"}, time.Nanosecond, base.Add(time.Second))
	msg = hub.rotationTurnGate(asking, pass)
	if msg == nil {
		t.Fatal("gate refused alice when alice was entitled")
	}
	if !pass.rotationTaken {
		t.Fatal("an allowed pass must mark the turn taken")
	}
	// The turn is stamped as given only at the commit, not by the gate.
	if st.RotationRecords()["alice"].Given != 1 {
		t.Fatalf("gate stamped alice's grant before the commit: %+v", st.RotationRecords()["alice"])
	}
	hub.rotationRecordGrant(asking, base.Add(2*time.Second))
	if got := st.RotationRecords()["alice"].Given; got != 2 {
		t.Fatalf("rotationRecordGrant did not stamp the commit: given = %d, want 2", got)
	}
}

func TestRotationTurnGateOffOrAlone(t *testing.T) {
	hub, s, st := rotationGateTestHub(t)
	asking := hub.connections["gate-alice"]
	st.RecordGrant("alice", time.Now().Add(-time.Second))

	// The operator switched the rotation off: first-asker-wins again.
	off := false
	orig := s.deps.Config.Hub.ContributorRotationEnabled
	s.deps.Config.Hub.ContributorRotationEnabled = &off
	t.Cleanup(func() { s.deps.Config.Hub.ContributorRotationEnabled = orig })
	if msg := hub.rotationTurnGate(asking, &selectPassState{}); msg != nil {
		t.Fatalf("gate refused with the rotation off: %+v", msg)
	}
	s.deps.Config.Hub.ContributorRotationEnabled = orig

	// A lone contributor is never refused: nobody else is waiting.
	hub.mu.Lock()
	delete(hub.connections, "gate-bob")
	hub.mu.Unlock()
	if msg := hub.rotationTurnGate(asking, &selectPassState{}); msg != nil {
		t.Fatalf("gate refused a lone contributor: %+v", msg)
	}
}

func TestRotationClaimGateGrantsRefusesAndContinuity(t *testing.T) {
	rotationTestOverride(t)
	_, s := clankerTestHub(t)
	enableContributorRotation(t, s)
	st := s.contributorRotation()
	base := time.Now()
	ctx := context.Background()

	// Two REST participants: alice (the caller below) and bob.
	st.NoteAsk("bob", base)
	st.RecordGrant("alice", base.Add(-time.Second))
	const role, repo = "scanner", "org/repo"
	const number = 12

	// Out of turn: refused, with a visible reason naming bob.
	extra := s.rotationClaimGate(ctx, clankerLaneIssues, role, repo, number, "alice")
	if extra == nil {
		t.Fatal("claim gate allowed alice while bob was entitled")
	}
	if holder, _ := extra["turn_holder"].(string); holder != "bob" {
		t.Fatalf("turn_holder = %v, want bob", extra["turn_holder"])
	}
	if reason, _ := extra["reason"].(string); !strings.Contains(reason, "bob") {
		t.Fatalf("refusal reason does not name the turn holder: %q", reason)
	}
	if _, ok := extra["turn_passes_at"]; !ok {
		t.Fatal("refusal does not name when the turn passes")
	}

	// Continuity: alice last worked this item inside the window, so the
	// rework is hers without the turn.
	st.NoteWorked(rotationItemKey(repo, number), "alice", base.Add(-time.Minute))
	if extra := s.rotationClaimGate(ctx, clankerLaneIssues, role, repo, number, "alice"); extra != nil {
		t.Fatalf("claim gate refused the continuity holder: %v", extra)
	}

	// A renewal of the caller's own claim is not new work: never refused.
	claims := s.clankerLaneClaims()
	if _, status, _, _ := claims.ClaimFleetCapped(role, repo, number, string(clankerLaneIssues), "alice", 0, "alice", 0); status != "claimed" {
		t.Fatalf("fixture claim status = %q, want claimed", status)
	}
	st.RecordGrant("bob", base) // bob just got work; alice would be entitled again
	st.NoteWorked(rotationItemKey(repo, number), "bob", base)
	if extra := s.rotationClaimGate(ctx, clankerLaneIssues, role, repo, number, "alice"); extra != nil {
		t.Fatalf("claim gate refused a renewal of alice's own claim: %v", extra)
	}

	// The reviewer lane is not rotated: a review grant is per-verdict.
	if extra := s.rotationClaimGate(ctx, clankerLaneReviewQueue, "reviewer", repo, number, "alice"); extra != nil {
		t.Fatalf("claim gate rotated the reviewer lane: %v", extra)
	}

	// A grant is stamped: the caller's count rises and it becomes the
	// item's last worker.
	s.rotationRecordClaimGrant(repo, number, "alice")
	records := st.RotationRecords()
	if records["alice"].Given != 2 {
		t.Fatalf("claim grant did not stamp the rotation: %+v", records["alice"])
	}
	if got := st.ContinuityHolder(rotationItemKey(repo, number), "", time.Minute, base.Add(time.Second)); got != "alice" {
		t.Fatalf("claim grant did not record the last worker: %q", got)
	}
}

func TestRotationParticipantsUnionOfRelayAndRest(t *testing.T) {
	hub, s := clankerTestHub(t)
	st := s.contributorRotation()
	now := time.Now()

	// An idle relay connection makes its login a participant; a busy one
	// does not.
	hub.mu.Lock()
	hub.connections["idle-conn"] = &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "idle-login", TrustTier: "contributor"},
		lastPong: now,
	}
	hub.connections["busy-conn"] = &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "busy-login", TrustTier: "contributor"},
		lastPong:    now,
		currentTask: &WSTaskAssign{TaskID: "ct-busy"},
	}
	hub.mu.Unlock()
	// A REST ask makes its login a participant too.
	st.NoteAsk("rest-login", now)

	// The hub's own participant set (the server delegates to the hub it
	// wired; this standalone hub carries the connections above).
	participants := hub.rotationParticipants(st)
	want := map[string]bool{"idle-login": true, "rest-login": true}
	for _, p := range participants {
		if want[p] {
			delete(want, p)
		} else if p == "busy-login" {
			t.Fatalf("busy-login counted as a rotation participant: %v", participants)
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing rotation participants %v in %v", want, participants)
	}
}

func TestRotationContributorRowsReadout(t *testing.T) {
	rotationTestOverride(t)
	hub, s := clankerTestHub(t)
	enableContributorRotation(t, s)
	st := s.contributorRotation()
	now := time.Now()

	// alice: one idle worker. bob: one busy worker, and bob was given work
	// a minute ago, so alice is whose turn it is.
	hub.mu.Lock()
	hub.connections["row-alice"] = &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", TrustTier: "contributor"},
		lastPong: now,
	}
	hub.connections["row-bob"] = &ContributorConnection{
		profile:     &ContributorProfile{GitHubUsername: "bob", TrustTier: "contributor"},
		lastPong:    now,
		currentTask: &WSTaskAssign{TaskID: "ct-bob"},
	}
	hub.mu.Unlock()
	st.RecordGrant("bob", now.Add(-time.Minute))

	tallies := map[string]*rotationFleetTally{
		"alice": {workers: 1, idle: 1},
		"bob":   {workers: 1, inFlight: 1},
	}
	rows := hub.rotationContributorRows(tallies)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want one per login", rows)
	}
	byLogin := map[string]FleetContributor{}
	for _, r := range rows {
		byLogin[r.Login] = r
	}
	alice := byLogin["alice"]
	if !alice.WhoseTurn || alice.IdleWorkers != 1 || alice.Workers != 1 || alice.InFlight != 0 {
		t.Fatalf("alice row = %+v, want whose_turn, 1 idle of 1 worker, 0 in flight", alice)
	}
	bob := byLogin["bob"]
	if bob.WhoseTurn || bob.Given != 1 || bob.InFlight != 1 || bob.LastGivenAt == "" {
		t.Fatalf("bob row = %+v, want not whose_turn, given 1, 1 in flight, last given stamped", bob)
	}
}

// The durable ledger never leaks into a live hive's contributors directory
// from these tests: the override in rotationTestOverride must be in effect
// for every server the test builds. A regression here would show as the
// test's temp path being ignored.
func TestContributorRotationLedgerPathOverride(t *testing.T) {
	path := rotationTestOverride(t)
	if got := contributorRotationStatePath(); got != path {
		t.Fatalf("contributorRotationStatePath = %q, want the override %q", got, path)
	}
	if err := os.WriteFile(path, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if got := contributorRotationStatePath(); got != path {
		t.Fatalf("contributorRotationStatePath with an existing file = %q, want %q", got, path)
	}
}
