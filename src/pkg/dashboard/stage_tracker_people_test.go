package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

var peopleT0 = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

func peopleItems() []StageTrackerItem {
	return []StageTrackerItem{
		{Repo: "acme/console", Number: 1, Kind: "issue", Author: "bob", AuthorKind: authorKindClanker,
			Claimant: &StageTrackerClaimant{Kind: claimantKindClanker, Login: "bob", Source: claimantSourceClaimLedger}},
		{Repo: "acme/console", Number: 2, Kind: "pr", Author: "alice", AuthorKind: authorKindHuman,
			LinkedPRs: []StageTrackerLinkedPR{{Number: 3, Author: "carol", AuthorKind: authorKindHuman}}},
		// A hive-authored PR and an outside bot's issue name no person.
		{Repo: "acme/console", Number: 4, Kind: "pr", Author: "hive-bot", AuthorKind: authorKindHive},
		{Repo: "acme/console", Number: 5, Kind: "issue", Author: "renovate[bot]", AuthorKind: authorKindClanker},
	}
}

func TestStageTrackerPersonLogins(t *testing.T) {
	got := stageTrackerPersonLogins(peopleItems())
	want := []string{"alice", "bob", "carol"}
	if len(got) != len(want) {
		t.Fatalf("logins = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("logins = %v, want %v", got, want)
		}
	}
}

// writePeopleBundle seals one evidence bundle for repo#number under root.
func writePeopleBundle(t *testing.T, root, repo string, number int, author evidence.Author, opened time.Time, merged *MergeEventFixture) {
	t.Helper()
	b := &evidence.Bundle{
		SchemaVersion: evidence.SchemaVersion, Repo: repo, Number: number, HeadSHA: "head" + string(rune('a'+number)),
		Author: author, CreatedAt: opened, UpdatedAt: opened,
	}
	if merged != nil {
		b.Merge = &evidence.MergeEvent{At: merged.at, Actor: "hive", Method: "squash", SHA: "m"}
	}
	if err := evidence.Seal(b, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, filepath.FromSlash(repo), "prs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, b.HeadSHA+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

type MergeEventFixture struct{ at time.Time }

func TestStageTrackerPeopleCounts(t *testing.T) {
	now := peopleT0
	weekAgo := now.Add(-6 * 24 * time.Hour)
	old := now.Add(-40 * 24 * time.Hour)

	// Registry: bob has a clanker with a registered backend and model.
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "bob.json"), []byte(`{"github_username":"bob","contributor_id":"c1","trust_tier":"trusted","registered_at":"2026-01-01T00:00:00Z","cli_backend":"claude-code","model":"glm-5.3"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Issue activity rollup: bob filed three issues (one this week), alice two (both old).
	rollup := IssueActivityRollup{Since: old, Issues: map[string]ghpkg.IssueActivity{
		"acme/console#1": {Repo: "acme/console", Number: 1, Author: "bob", CreatedAt: weekAgo},
		"acme/console#2": {Repo: "acme/console", Number: 2, Author: "bob", CreatedAt: old},
		"acme/console#3": {Repo: "acme/console", Number: 3, Author: "bob", CreatedAt: old.Add(-time.Hour)},
		"acme/console#4": {Repo: "acme/console", Number: 4, Author: "alice", CreatedAt: old},
		"acme/console#5": {Repo: "acme/console", Number: 5, Author: "alice", CreatedAt: old.Add(-2 * time.Hour)},
	}}
	rollupRaw, err := json.Marshal(rollup)
	if err != nil {
		t.Fatal(err)
	}
	prevRollup := issueActivityPath
	issueActivityPath = filepath.Join(t.TempDir(), "issue-activity.json")
	t.Cleanup(func() { issueActivityPath = prevRollup })
	if err := os.WriteFile(issueActivityPath, rollupRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Evidence bundles: bob one merged this week and one still open from
	// long ago; alice one opened this week; the markers carry the identity
	// a profile-less clanker (carol) would fall back to.
	root := t.TempDir()
	prevRoot := ghpkg.ReviewEvidenceRoot
	ghpkg.ReviewEvidenceRoot = root
	t.Cleanup(func() { ghpkg.ReviewEvidenceRoot = prevRoot })
	writePeopleBundle(t, root, "acme/console", 10, evidence.Author{Login: "bob", Kind: evidence.AuthorAgent, Backend: "codex", Model: "gpt-6"}, weekAgo, &MergeEventFixture{at: now.Add(-2 * 24 * time.Hour)})
	writePeopleBundle(t, root, "acme/console", 11, evidence.Author{Login: "bob", Kind: evidence.AuthorAgent, Backend: "codex", Model: "gpt-6"}, old, nil)
	writePeopleBundle(t, root, "acme/console", 12, evidence.Author{Login: "alice", Kind: evidence.AuthorHuman}, now.Add(-3*24*time.Hour), nil)
	writePeopleBundle(t, root, "acme/console", 13, evidence.Author{Login: "carol", Kind: evidence.AuthorAgent, Backend: "opencode", Model: "kimi-k3"}, weekAgo, &MergeEventFixture{at: old})

	// Clanker ledger: one linked record (grab this week) and one pending grab.
	resolution := clankerResolutionFile{
		Version: clankerResolutionVersion, ReworkSince: old, BackfilledAt: now,
		Grabs: map[string]time.Time{"bob|acme/console#9": now.Add(-2 * 24 * time.Hour)},
		PRs: []ClankerPRRecord{{
			Username: "bob", Repo: "acme/console", PR: 10, Issue: 1,
			GrabbedAt: now.Add(-3 * 24 * time.Hour), LinkedAt: now.Add(-2 * 24 * time.Hour),
			State: clankerPRStateMerged, ResolvedAt: now.Add(-2 * 24 * time.Hour), ReworkTracked: true,
		}},
	}
	resolutionRaw, err := json.Marshal(resolution)
	if err != nil {
		t.Fatal(err)
	}
	prevResolution := clankerResolutionPath
	clankerResolutionPath = filepath.Join(t.TempDir(), "clanker-resolution.json")
	t.Cleanup(func() { clankerResolutionPath = prevResolution })
	if err := os.WriteFile(clankerResolutionPath, resolutionRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Live claim ledger: alice holds one human claim, taken this week. The
	// ledger's clock is pinned so the claim lands inside the fixture's
	// week whatever wall-clock time the suite runs at.
	s := newTestServer()
	l, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	l.SetNow(func() time.Time { return now.Add(-time.Hour) })
	if _, err := l.Claim(claims.Request{Repo: "acme/console", Issue: 2, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	s.deps = &Dependencies{IssueClaims: l}

	people := s.stageTrackerPeople(peopleItems(), now)
	if len(people) != 3 {
		t.Fatalf("people = %+v, want bob / alice / carol", people)
	}
	byLogin := map[string]StageTrackerPerson{}
	for _, p := range people {
		byLogin[p.Login] = p
	}
	bob := byLogin["bob"]
	if !bob.Clanker || bob.Backend != "claude-code" || bob.Model != "glm-5.3" {
		t.Errorf("bob registry identity = %+v", bob)
	}
	if bob.IssuesFiled != 3 || bob.IssuesFiledWeek != 1 {
		t.Errorf("bob issues = %d/%d, want 3/1", bob.IssuesFiled, bob.IssuesFiledWeek)
	}
	if bob.PROpened != 2 || bob.PROpenedWeek != 1 {
		t.Errorf("bob prs opened = %d/%d, want 2/1", bob.PROpened, bob.PROpenedWeek)
	}
	if bob.PRMerged != 1 || bob.PRMergedWeek != 1 {
		t.Errorf("bob prs merged = %d/%d, want 1/1", bob.PRMerged, bob.PRMergedWeek)
	}
	if bob.Claims != 2 || bob.ClaimsWeek != 2 {
		t.Errorf("bob claims = %d/%d, want 2/2 (record + pending grab)", bob.Claims, bob.ClaimsWeek)
	}
	alice := byLogin["alice"]
	if alice.Clanker || alice.Backend != "" || alice.Model != "" {
		t.Errorf("alice is not a plain human: %+v", alice)
	}
	if alice.IssuesFiled != 2 || alice.IssuesFiledWeek != 0 {
		t.Errorf("alice issues = %d/%d, want 2/0", alice.IssuesFiled, alice.IssuesFiledWeek)
	}
	if alice.PROpened != 1 || alice.PROpenedWeek != 1 || alice.PRMerged != 0 {
		t.Errorf("alice prs = opened %d/%d merged %d, want 1/1/0", alice.PROpened, alice.PROpenedWeek, alice.PRMerged)
	}
	if alice.Claims != 1 || alice.ClaimsWeek != 1 {
		t.Errorf("alice claims = %d/%d, want 1/1 (live ledger)", alice.Claims, alice.ClaimsWeek)
	}
	carol := byLogin["carol"]
	if carol.Clanker {
		t.Errorf("carol marked registered without a profile: %+v", carol)
	}
	if carol.Backend != "opencode" || carol.Model != "kimi-k3" {
		t.Errorf("carol marker identity = %+v, want the attribution markers", carol)
	}
	if carol.PRMerged != 1 || carol.PRMergedWeek != 0 {
		t.Errorf("carol merged = %d/%d, want 1/0", carol.PRMerged, carol.PRMergedWeek)
	}
}

// A feed that names no person carries no people at all.
func TestStageTrackerPeopleNone(t *testing.T) {
	s := newTestServer()
	if got := s.stageTrackerPeople([]StageTrackerItem{{Kind: "pr", Author: "hive-bot", AuthorKind: authorKindHive}}, peopleT0); got != nil {
		t.Fatalf("people = %+v, want nil", got)
	}
}
