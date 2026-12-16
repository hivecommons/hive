package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestIsBotOrTestLogin pins the NAME-only bot/app/test login predicate. The
// tricky cases are the real-person logins that merely CONTAIN a bot/test token
// — they must stay allowed, while a renamed/cloned bot such as the one that
// reached the live store ("kubestellar-bot-zz1") must not. A bare "bot"
// segment still matches by name; registration then asks GitHub
// (TestContributorLoginRefused), and the boot pass spares profiles with
// standing (#24354).
func TestIsBotOrTestLogin(t *testing.T) {
	t.Setenv(contributorLoginAllowlistEnv, "")
	cases := map[string]bool{
		// Bot / app identities.
		"kubestellar-bot-zz1": true, // the live record: renamed/cloned bot
		"kubestellar-bot":     true,
		"renovate-bot":        true,
		"my_bot":              true,
		"dependabot[bot]":     true, // GitHub App suffix
		"github-actions[bot]": true,
		// Synthetic test/probe identities.
		"zzz-probe-xyz-1138": true,
		"seed-user":          true,
		"dummy":              true,
		"":                   true,
		// Real humans whose names merely contain a token.
		"talbot":       false,
		"attested":     false,
		"testuser123":  false,
		"newhuman42":   false,
		"abot":         false,
		"bobby-botson": false, // "botson" is not the whole segment "bot"
	}
	for login, want := range cases {
		if got := isBotOrTestLogin(login); got != want {
			t.Errorf("isBotOrTestLogin(%q) = %v, want %v", login, got, want)
		}
	}
}

// TestIsBotOrTestLoginAllowlistOverride confirms an operator can un-block a
// real login whose name trips the heuristic without a code change.
func TestIsBotOrTestLoginAllowlistOverride(t *testing.T) {
	t.Setenv(contributorLoginAllowlistEnv, "someone-else, Renovate-Bot ")
	if isBotOrTestLogin("renovate-bot") {
		t.Fatal("allowlisted login should not be treated as a bot")
	}
	if !isBotOrTestLogin("kubestellar-bot-zz1") {
		t.Fatal("non-allowlisted bot login must still be rejected")
	}
}

// stubGitHubAccountType replaces the GitHub account-type lookup for a test.
// Logins absent from types are reported as not existing on GitHub.
func stubGitHubAccountType(t *testing.T, types map[string]string) *[]string {
	t.Helper()
	var calls []string
	orig := lookupGitHubAccountType
	lookupGitHubAccountType = func(login string) (string, error) {
		calls = append(calls, login)
		if typ, ok := types[login]; ok {
			return typ, nil
		}
		return "", errGitHubAccountNotFound
	}
	t.Cleanup(func() { lookupGitHubAccountType = orig })
	return &calls
}

// TestContributorLoginRefused pins the registration guard (#24354): a bare
// "bot" segment is cleared only by GitHub reporting a User account, while an
// App "[bot]" identity or a synthetic test login is refused without asking.
func TestContributorLoginRefused(t *testing.T) {
	t.Setenv(contributorLoginAllowlistEnv, "")
	calls := stubGitHubAccountType(t, map[string]string{
		"alice-bot":    githubAccountTypeUser,
		"renovate-bot": "Bot",
	})
	cases := map[string]bool{
		"alice-bot":           false, // GitHub: type User
		"renovate-bot":        true,  // GitHub: type Bot
		"kubestellar-bot-zz1": true,  // GitHub: no such account
		"dependabot[bot]":     true,  // App identity, never looked up
		"something[bot]":      true,
		"seed-bot":            true, // test segment, never looked up
		"newhuman42":          false,
		"":                    true,
	}
	for login, want := range cases {
		got, err := contributorLoginRefused(login)
		if err != nil {
			t.Errorf("contributorLoginRefused(%q) err = %v", login, err)
		}
		if got != want {
			t.Errorf("contributorLoginRefused(%q) = %v, want %v", login, got, want)
		}
	}
	for _, c := range *calls {
		if c != "alice-bot" && c != "renovate-bot" && c != "kubestellar-bot-zz1" {
			t.Errorf("unexpected GitHub lookup for %q", c)
		}
	}
}

// TestContributorLoginRefusedLookupFailure: an unreachable GitHub refuses the
// bare-bot login but reports the lookup error, so the caller asks for a retry.
func TestContributorLoginRefusedLookupFailure(t *testing.T) {
	t.Setenv(contributorLoginAllowlistEnv, "")
	orig := lookupGitHubAccountType
	lookupGitHubAccountType = func(string) (string, error) { return "", errors.New("timeout") }
	t.Cleanup(func() { lookupGitHubAccountType = orig })
	refused, err := contributorLoginRefused("alice-bot")
	if !refused || err == nil {
		t.Fatalf("refused=%v err=%v, want refused with a lookup error", refused, err)
	}
}

// TestContributeRegisterAcceptsBotNamedGitHubUser is the #24354 registration
// case: a contributor's agent under its own GitHub user account ("alice-bot",
// type User) registers, while an App identity is still refused.
func TestContributeRegisterAcceptsBotNamedGitHubUser(t *testing.T) {
	setupContributeEnv(t)
	t.Setenv(contributorLoginAllowlistEnv, "")
	stubGitHubAccountType(t, map[string]string{"alice-bot": githubAccountTypeUser})
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	register := func(username string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"github_username": username})
		req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, req)
		return w
	}
	if w := register("alice-bot"); w.Code != http.StatusOK {
		t.Fatalf("alice-bot (GitHub User): expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if p, err := loadContributorProfile("alice-bot"); err != nil || p == nil {
		t.Fatalf("expected a stored alice-bot profile (err=%v)", err)
	}
	if w := register("something[bot]"); w.Code != http.StatusBadRequest {
		t.Fatalf("something[bot]: expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

// TestContributeRegisterRejectsBotIdentities proves neither a bot/app identity
// nor a renamed duplicate ever becomes a newcomer contributor record.
func TestContributeRegisterRejectsBotIdentities(t *testing.T) {
	for _, username := range []string{
		"kubestellar-bot-zz1", // renamed/cloned bot — the live record; not a GitHub User
		"renovate-bot",        // GitHub reports type Bot
		"zzz-probe-xyz-1138",
	} {
		t.Run(username, func(t *testing.T) {
			setupContributeEnv(t)
			t.Setenv(contributorLoginAllowlistEnv, "")
			stubGitHubAccountType(t, map[string]string{"renovate-bot": "Bot"})
			s := NewServer(0, slog.Default())
			s.registerContributeRoutes()

			body, _ := json.Marshal(map[string]string{"github_username": username})
			req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBuffer(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %q, got %d: %s", username, w.Code, w.Body.String())
			}
			if _, err := os.Stat(filepath.Join(getContributorsDir(), username+".json")); !os.IsNotExist(err) {
				t.Fatalf("bot identity %q must not create a profile file (stat err=%v)", username, err)
			}
			for _, p := range listContributorProfiles() {
				if p.GitHubUsername == username {
					t.Fatalf("bot identity %q must not appear as a contributor", username)
				}
			}
		})
	}
}

// TestContributeRegisterAcceptsLegitHuman proves the guard does not block a
// real new human from registering as a newcomer.
func TestContributeRegisterAcceptsLegitHuman(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	body := `{"github_username":"newhuman42"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for a real human, got %d: %s", w.Code, w.Body.String())
	}
	p, err := loadContributorProfile("newhuman42")
	if err != nil || p == nil {
		t.Fatalf("expected a stored profile, got %v (err=%v)", p, err)
	}
	if p.TrustTier != "newcomer" {
		t.Errorf("trust tier = %q, want newcomer", p.TrustTier)
	}
}

// TestQuarantineBotContributorProfiles is the cleanup path for records that
// predate the guard. It moves a bot profile into quarantine/ (never deletes),
// leaves a real human untouched, and is idempotent.
func TestQuarantineBotContributorProfiles(t *testing.T) {
	setupContributeEnv(t)
	t.Setenv(contributorLoginAllowlistEnv, "")

	bot := &ContributorProfile{GitHubUsername: "kubestellar-bot-zz1", ContributorID: "c-bot", TrustTier: "newcomer"}
	human := &ContributorProfile{GitHubUsername: "realperson", ContributorID: "c-human", TrustTier: "newcomer"}
	for _, p := range []*ContributorProfile{bot, human} {
		if err := saveContributorProfile(p); err != nil {
			t.Fatalf("save %s: %v", p.GitHubUsername, err)
		}
	}

	moved, err := quarantineBotContributorProfiles()
	if err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	if len(moved) != 1 || moved[0] != "kubestellar-bot-zz1" {
		t.Fatalf("moved = %v, want [kubestellar-bot-zz1]", moved)
	}

	// The quarantined profile's bytes are preserved under quarantine/.
	qpath := filepath.Join(getContributorsDir(), contributorQuarantineDir, "kubestellar-bot-zz1.json")
	if _, err := os.Stat(qpath); err != nil {
		t.Fatalf("quarantined file missing: %v", err)
	}
	// And it no longer appears in the live store, while the real human remains.
	foundHuman := false
	for _, p := range listContributorProfiles() {
		if p.GitHubUsername == "kubestellar-bot-zz1" {
			t.Fatal("quarantined bot must not be listed as a contributor")
		}
		if p.GitHubUsername == "realperson" {
			foundHuman = true
		}
	}
	if !foundHuman {
		t.Fatal("real human profile must remain in the live store")
	}

	// Idempotent: a second run moves nothing.
	moved2, err := quarantineBotContributorProfiles()
	if err != nil {
		t.Fatalf("second quarantine: %v", err)
	}
	if len(moved2) != 0 {
		t.Fatalf("second run moved = %v, want none", moved2)
	}
}

// TestQuarantineSparesProfileWithStanding is the #24354 boot case: a verified
// "alice-bot" contributor with completed work stays in the live store, while a
// zero-activity bot-named self-registration is still quarantined.
func TestQuarantineSparesProfileWithStanding(t *testing.T) {
	setupContributeEnv(t)
	t.Setenv(contributorLoginAllowlistEnv, "")

	working := &ContributorProfile{
		GitHubUsername: "alice-bot", ContributorID: "c-alice", TrustTier: contributorTierContributor,
		GitHubVerifiedAt: "2026-12-01T00:00:00Z", TasksCompleted: 5, TasksWithPR: 5,
	}
	unused := &ContributorProfile{GitHubUsername: "kubestellar-bot-zz1", ContributorID: "c-bot", TrustTier: contributorTierNewcomer}
	for _, p := range []*ContributorProfile{working, unused} {
		if err := saveContributorProfile(p); err != nil {
			t.Fatalf("save %s: %v", p.GitHubUsername, err)
		}
	}

	moved, err := quarantineBotContributorProfiles()
	if err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	if len(moved) != 1 || moved[0] != "kubestellar-bot-zz1" {
		t.Fatalf("moved = %v, want [kubestellar-bot-zz1]", moved)
	}
	p, err := loadContributorProfile("alice-bot")
	if err != nil || p == nil {
		t.Fatalf("alice-bot must stay in the live store (err=%v)", err)
	}
	if p.TrustTier != contributorTierContributor || p.TasksCompleted != 5 {
		t.Fatalf("alice-bot changed: tier=%q tasks=%d", p.TrustTier, p.TasksCompleted)
	}

	// Verified ownership alone, or completed work alone, is enough.
	for _, p := range []*ContributorProfile{
		{GitHubUsername: "bob-bot", ContributorID: "c-bob", TrustTier: contributorTierNewcomer, GitHubVerifiedAt: "2026-12-01T00:00:00Z"},
		{GitHubUsername: "carol_bot", ContributorID: "c-carol", TrustTier: contributorTierNewcomer, TasksCompleted: 1},
	} {
		if !contributorProfileHasStanding(p) {
			t.Errorf("%s should have standing", p.GitHubUsername)
		}
	}
}

// TestRestoreQuarantinedContributorProfiles: a profile quarantined by mistake
// comes back with its tier, history and token — when the operator allowlists
// the login, or when the profile has standing — unless a live profile for the
// login exists; an unused bot record stays quarantined (#24354).
func TestRestoreQuarantinedContributorProfiles(t *testing.T) {
	setupContributeEnv(t)
	t.Setenv(contributorLoginAllowlistEnv, "dave-bot")
	dir := getContributorsDir()
	qdir := filepath.Join(dir, contributorQuarantineDir)
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, p ContributorProfile) []byte {
		t.Helper()
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return data
	}
	history := []ContributorTierChange{{Tier: contributorTierContributor}}
	allowlisted := write(filepath.Join(qdir, "dave-bot.json"), ContributorProfile{
		GitHubUsername: "dave-bot", ContributorID: "c-dave", TrustTier: contributorTierContributor,
		TierHistory: history, RegistrationToken: "hash-dave",
	})
	standing := write(filepath.Join(qdir, "alice-bot.json"), ContributorProfile{
		GitHubUsername: "alice-bot", ContributorID: "c-alice", TrustTier: contributorTierContributor,
		TierHistory: history, RegistrationToken: "hash-alice",
		GitHubVerifiedAt: "2026-12-01T00:00:00Z", TasksCompleted: 5,
	})
	write(filepath.Join(qdir, "kubestellar-bot-zz1.json"), ContributorProfile{
		GitHubUsername: "kubestellar-bot-zz1", ContributorID: "c-bot", TrustTier: contributorTierNewcomer,
	})
	// erin-bot has standing but re-registered meanwhile: never overwritten.
	write(filepath.Join(qdir, "erin-bot.json"), ContributorProfile{
		GitHubUsername: "erin-bot", ContributorID: "c-erin-old", TrustTier: contributorTierContributor, TasksCompleted: 3,
	})
	newer := write(filepath.Join(dir, "erin-bot.json"), ContributorProfile{
		GitHubUsername: "erin-bot", ContributorID: "c-erin-new", TrustTier: contributorTierNewcomer,
	})

	restored, skipped, err := restoreQuarantinedContributorProfiles()
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	got := map[string]bool{}
	for _, l := range restored {
		got[l] = true
	}
	if len(restored) != 2 || !got["dave-bot"] || !got["alice-bot"] {
		t.Fatalf("restored = %v, want alice-bot and dave-bot", restored)
	}
	if len(skipped) != 1 || skipped[0] != "erin-bot" {
		t.Fatalf("skipped = %v, want [erin-bot]", skipped)
	}
	for login, want := range map[string][]byte{"dave-bot": allowlisted, "alice-bot": standing, "erin-bot": newer} {
		data, err := os.ReadFile(filepath.Join(dir, login+".json"))
		if err != nil {
			t.Fatalf("%s not in live store: %v", login, err)
		}
		if !bytes.Equal(data, want) {
			t.Errorf("%s bytes changed on restore:\n got %s\nwant %s", login, data, want)
		}
	}
	if _, err := os.Stat(filepath.Join(qdir, "kubestellar-bot-zz1.json")); err != nil {
		t.Fatalf("unused bot record must stay quarantined: %v", err)
	}
	if _, err := os.Stat(filepath.Join(qdir, "erin-bot.json")); err != nil {
		t.Fatalf("conflicting quarantined record must stay quarantined: %v", err)
	}

	// The restored profile reads back with tier, history and token intact.
	p, err := loadContributorProfile("alice-bot")
	if err != nil || p == nil || p.TrustTier != contributorTierContributor || len(p.TierHistory) != 1 || p.RegistrationToken != "hash-alice" {
		t.Fatalf("alice-bot restored wrong: %+v (err=%v)", p, err)
	}

	// Idempotent, and the boot quarantine does not re-move what was restored.
	if r2, _, err := restoreQuarantinedContributorProfiles(); err != nil || len(r2) != 0 {
		t.Fatalf("second restore = %v (err=%v), want none", r2, err)
	}
	moved, err := quarantineBotContributorProfiles()
	if err != nil || len(moved) != 1 || moved[0] != "erin-bot" {
		t.Fatalf("quarantine after restore moved %v (err=%v), want only the zero-activity erin-bot", moved, err)
	}
	// Quarantining the newer erin-bot never overwrites the older record.
	old := readContributorProfileFile(filepath.Join(qdir, "erin-bot.json"))
	if old == nil || old.ContributorID != "c-erin-old" {
		t.Fatalf("older quarantined erin-bot overwritten: %+v", old)
	}
	if _, err := os.Stat(filepath.Join(dir, "alice-bot.json")); err != nil {
		t.Fatalf("restored alice-bot re-quarantined: %v", err)
	}
	// The next boot brings the older erin-bot (with standing) back.
	if r3, _, err := restoreQuarantinedContributorProfiles(); err != nil || len(r3) != 1 || r3[0] != "erin-bot" {
		t.Fatalf("third restore = %v (err=%v), want [erin-bot]", r3, err)
	}
}

// TestQuarantineKeepsRegisteredBotNamedGitHubUser is the #24401 case: a
// bot-named login that GitHub confirmed as a User at registration survives the
// boot pass before its first completed task, while a legacy zero-activity
// profile without the recorded account type is still quarantined.
func TestQuarantineKeepsRegisteredBotNamedGitHubUser(t *testing.T) {
	setupContributeEnv(t)
	t.Setenv(contributorLoginAllowlistEnv, "")
	stubGitHubAccountType(t, map[string]string{"alice-bot": githubAccountTypeUser})
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	body, _ := json.Marshal(map[string]string{"github_username": "alice-bot"})
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("register alice-bot: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	legacy := &ContributorProfile{GitHubUsername: "legacy-bot", ContributorID: "c-legacy", TrustTier: contributorTierNewcomer}
	if err := saveContributorProfile(legacy); err != nil {
		t.Fatalf("save legacy: %v", err)
	}

	moved, err := quarantineBotContributorProfiles()
	if err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	if len(moved) != 1 || moved[0] != "legacy-bot" {
		t.Fatalf("moved = %v, want [legacy-bot]", moved)
	}
	p, err := loadContributorProfile("alice-bot")
	if err != nil || p == nil {
		t.Fatalf("alice-bot must stay live after the boot pass (err=%v)", err)
	}
	if p.GitHubAccountType != githubAccountTypeUser {
		t.Errorf("GitHubAccountType = %q, want %q", p.GitHubAccountType, githubAccountTypeUser)
	}
	if p.GitHubVerifiedAt != "" {
		t.Errorf("GitHubVerifiedAt = %q, must stay empty", p.GitHubVerifiedAt)
	}
}
