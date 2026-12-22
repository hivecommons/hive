package dashboard

// Durability of the role-work lane claim store (hivecommons/hive#25906).
//
// The store used to be a process-local map, so a hive restart forgot every
// live claim: the lane GET dropped its claimed_by to "-" while the claim
// endpoint still answered held for a holder only the previous process ever
// knew, and idle workers re-skipped the item until the claim's TTL lapsed.
// These tests pin the fix: claims, releases and post-push settlements round-
// trip through the durable ledger file, a fresh store (or a fresh server)
// restores them, and records that can no longer be renewed do not come back.

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// laneClaimTestLogger discards log output; the load/save warning paths are
// exercised by their outcomes, not their log lines.
func laneClaimTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestLaneClaimStoreRoundTripsClaimsAcrossRestart is the core durability
// property: a claim taken before a restart is live after it — refused by
// name for another holder, renewed for its own.
func TestLaneClaimStoreRoundTripsClaimsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lane-claims.json")
	logger := laneClaimTestLogger()
	base := time.Now().Add(-time.Minute)

	before := newClankerLaneClaimStore()
	before.now = func() time.Time { return base }
	before.persistTo(path, true, logger)
	if _, status, _ := before.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice#worker-1"); status != "claimed" {
		t.Fatalf("claim before restart = %q", status)
	}

	// The restart: a fresh store built on the same durable state. The clock
	// moves forward but stays inside the claim's TTL.
	after := newClankerLaneClaimStore()
	after.now = func() time.Time { return base.Add(time.Second) }
	after.persistTo(path, true, logger)

	claim, held := after.liveClaim("scanner", "myorg/repo1", 7)
	if !held || claim.Holder != "alice#worker-1" {
		t.Fatalf("restored claim = %+v held=%v, want alice#worker-1", claim, held)
	}
	if _, status, blocked := after.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob#worker-2"); status != "held" || blocked == nil || blocked.Holder != "alice#worker-1" {
		t.Fatalf("other holder after restart = %q blocked=%+v, want held by alice#worker-1", status, blocked)
	}
	if _, status, _ := after.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice#worker-1"); status != "renewed" {
		t.Fatalf("own re-claim after restart = %q, want renewed", status)
	}
}

// TestLaneClaimStoreDropsExpiredRecordsAtLoad pins that a record past its
// expiry is not restored: a claim that can no longer be renewed must not be
// able to come back from disk and strand the item for another TTL.
func TestLaneClaimStoreDropsExpiredRecordsAtLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lane-claims.json")
	logger := laneClaimTestLogger()
	// A clock two hours back, so the claim's 30-minute TTL is already spent
	// by the time the restarted store reads it.
	stale := time.Now().Add(-2 * time.Hour)
	before := newClankerLaneClaimStore()
	before.now = func() time.Time { return stale }
	before.persistTo(path, true, logger)
	if _, status, _ := before.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice#worker-1"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("claim was not persisted: %v", err)
	}

	after := newClankerLaneClaimStore()
	after.now = func() time.Time { return time.Now() }
	after.persistTo(path, true, logger)
	if _, held := after.liveClaim("scanner", "myorg/repo1", 7); held {
		t.Fatal("an expired claim was restored from disk")
	}
	if _, status, _ := after.Claim("scanner", "myorg/repo1", 7, "issue_lane", "bob#worker-2"); status != "claimed" {
		t.Fatalf("claim after a lapsed hold = %q, want claimed", status)
	}
}

// TestLaneClaimStorePersistsReleaseAndSettlement pins the release half: a
// released claim stays released after a restart, and an item released after
// a push stays settled with CI/review instead of being re-offered on boot.
func TestLaneClaimStorePersistsReleaseAndSettlement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lane-claims.json")
	logger := laneClaimTestLogger()
	base := time.Now().Add(-time.Minute)

	before := newClankerLaneClaimStore()
	before.now = func() time.Time { return base }
	before.persistTo(path, true, logger)
	if _, status, _ := before.Claim("ci-maintainer", "myorg/repo1", 21, "fix_ci", "alice#worker-1"); status != "claimed" {
		t.Fatalf("claim = %q", status)
	}
	if status, _, _ := before.ReleaseWithOutcome("ci-maintainer", "myorg/repo1", 21, "alice#worker-1", "completed", "head_pushed", "feed0000"); status != "released" {
		t.Fatalf("release = %q", status)
	}

	after := newClankerLaneClaimStore()
	after.now = func() time.Time { return base.Add(time.Second) }
	after.persistTo(path, true, logger)
	if _, held := after.liveClaim("ci-maintainer", "myorg/repo1", 21); held {
		t.Fatal("a released claim was restored from disk")
	}
	// Same head: still settling, exactly as before the restart.
	if !after.settledFor("ci-maintainer", "myorg/repo1", 21, "feed0000") {
		t.Fatal("a post-push settlement did not survive the restart")
	}
	// A moved head clears it, exactly as before the restart.
	if after.settledFor("ci-maintainer", "myorg/repo1", 21, "deadbeef") {
		t.Fatal("a moved head did not clear the restored settlement")
	}
}

// TestLaneClaimStoreStartsEmptyOnUnreadableLedger pins the failure mode: a
// corrupt ledger file must not take the work lanes down — the store starts
// empty and the next claim rewrites the file.
func TestLaneClaimStoreStartsEmptyOnUnreadableLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lane-claims.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("seed corrupt ledger: %v", err)
	}
	st := newClankerLaneClaimStore()
	st.persistTo(path, true, laneClaimTestLogger())
	if _, held := st.liveClaim("scanner", "myorg/repo1", 7); held {
		t.Fatal("a corrupt ledger restored a claim")
	}
	if _, status, _ := st.Claim("scanner", "myorg/repo1", 7, "issue_lane", "alice#worker-1"); status != "claimed" {
		t.Fatalf("claim after corrupt ledger = %q", status)
	}
	// The claim rewrote the file, so the next boot is durable again.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rewritten ledger: %v", err)
	}
	var snap clankerLaneClaimsSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatalf("rewritten ledger is not valid JSON: %v", err)
	}
	if len(snap.Claims) != 1 {
		t.Fatalf("rewritten ledger claims = %d, want 1", len(snap.Claims))
	}
}

// TestLaneClaimsSurviveAServerRestart exercises the acceptance criteria end
// to end over the HTTP surface: a claim taken on one server is reported by a
// fresh server built over the same durable state — the lane GET names the
// holder on the row, another worker's claim is refused by name, and the
// holding worker's own re-claim renews.
func TestLaneClaimsSurviveAServerRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", dir)
	issues := []map[string]any{
		{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
			"labels": []any{"stage/010-actionable"}},
	}
	before := roleWorkTestServer(t, issues...)
	rec := roleWorkPost(t, before, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim before restart = %d %s", rec.Code, rec.Body.String())
	}

	// The restart: a second server over the same contributors dir. Its store
	// loads the persisted claims at first use, like a rebooted hive.
	after := roleWorkTestServer(t, issues...)
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "trusted",
	})
	after.deps.Config.Hub.ClankerAgentGrants = append(after.deps.Config.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "bob", Role: "scanner"})

	// The lane reports the holder on the row: a worker can tell a real holder
	// from a stale record without attempting a claim.
	rec = roleWorkGet(t, after, "/api/contribute/role-work?role=scanner", "bob")
	if rec.Code != http.StatusOK {
		t.Fatalf("lane after restart = %d %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode lane: %v", err)
	}
	var row *clankerRoleWorkItem
	for i := range resp.Items {
		if resp.Items[i].Number == 1 {
			row = &resp.Items[i]
		}
	}
	if row == nil {
		t.Fatalf("item #1 is not in the lane after restart: %+v", resp.Items)
	}
	if row.ClaimedBy != "alice#worker-1" || row.ClaimExpiresAt.IsZero() {
		t.Fatalf("restored row = claimed_by %q expires_at %v, want alice#worker-1 with an expiry", row.ClaimedBy, row.ClaimExpiresAt)
	}

	// Another worker is refused by name, exactly as before the restart.
	rec = roleWorkPost(t, after, "/api/contribute/role-work/claim", "bob",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-2"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("other worker claim after restart = %d %s, want 409 held", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if body["held_by"] != "alice#worker-1" {
		t.Fatalf("refusal names %v, want alice#worker-1", body["held_by"])
	}

	// The holding worker's own re-claim renews its restored claim.
	rec = roleWorkPost(t, after, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "scanner", "repo": "myorg/repo1", "number": 1, "instance": "worker-1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("own re-claim after restart = %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode re-claim: %v", err)
	}
	if body["status"] != "renewed" {
		t.Fatalf("own re-claim after restart = %v, want renewed", body["status"])
	}
}
