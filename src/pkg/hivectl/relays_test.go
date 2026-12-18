package hivectl

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func relayFixture() *ProfileSet {
	return &ProfileSet{
		Version: ProfilesVersion,
		Active:  "acme",
		Profiles: []Profile{
			{Name: "acme", Hub: "wss://acme.example/contribute", ContributorID: "acme-id", RegistrationToken: "acme-token", Backend: "claude", Model: "base-model"},
		},
	}
}

// Two relays on one hive are the point of #24315: both share the hive's
// registration and each projects its own backend, model, effort and session.
func TestAddRelayProjectsTwoInstancesOnOneHive(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	// The base file is what a hand-copied workaround inherited AGENT_MODEL from.
	writeEnv(t, base.dir, "AGENT_BACKEND=claude\nAGENT_MODEL=base-model\nAGENT_REASONING_EFFORT=low\n")
	set := relayFixture()
	if err := set.AddRelay("acme", Relay{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if err := set.AddRelay("ACME", Relay{Name: "acme-codex", Backend: "codex", Model: "gpt-5.3-codex"}); err != nil {
		t.Fatal(err)
	}
	if err := base.Commit(set); err != nil {
		t.Fatal(err)
	}

	want := map[string]map[string]string{
		"acme-opus":  {"AGENT_BACKEND": "claude", "AGENT_MODEL": "claude-opus-4-6", "AGENT_REASONING_EFFORT": "high", "HIVE_SESSION": "acme-opus"},
		"acme-codex": {"AGENT_BACKEND": "codex", "AGENT_MODEL": "gpt-5.3-codex", "AGENT_REASONING_EFFORT": "", "HIVE_SESSION": "acme-codex"},
	}
	for name, keys := range want {
		dir, err := base.ProjectProfile(name)
		if err != nil {
			t.Fatalf("ProjectProfile(%s): %v", name, err)
		}
		if dir != filepath.Join(base.dir, "instances", name) {
			t.Fatalf("instance dir = %s", dir)
		}
		env, err := readEnvFile(NewProfileStore(dir).EnvPath())
		if err != nil {
			t.Fatal(err)
		}
		keys["HIVE_HUB"] = "wss://acme.example/contribute"
		keys["HIVE_REGISTRATION_TOKEN"] = "acme-token"
		keys["CONTRIBUTOR_ID"] = "acme-id"
		for key, value := range keys {
			if got := env.value(key); got != value {
				t.Errorf("%s: %s = %q, want %q", name, key, got, value)
			}
		}
		projected, err := NewProfileStore(dir).Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(projected.Profiles) != 1 || projected.Profiles[0].Name != "acme" || projected.Profiles[0].Relays != nil {
			t.Errorf("%s projected profiles = %#v, want only acme without relays", name, projected.Profiles)
		}
	}
}

func TestProjectProfileQuotaReserves(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	if err := os.WriteFile(store.Path(), []byte(`
version: 1
active: acme
profiles:
  - name: acme
    hub: wss://acme.example/contribute
    quota_reserve:
      min_remaining_pct: 15
    relays:
      - name: acme-codex
        backend: codex
        model: gpt-5
        quota_reserve:
          min_remaining_pct: 10
          short_min_remaining_pct: 0
          weekly_min_remaining_pct: 25
      - name: acme-default
        backend: codex
        model: gpt-5
`), 0600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][3]string{
		"acme":         {"15", "", ""},
		"acme-codex":   {"10", "0", "25"},
		"acme-default": {},
	} {
		dir, err := store.ProjectProfile(name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := readEnvFile(filepath.Join(dir, "contributor.env"))
		if err != nil {
			t.Fatal(err)
		}
		for i, key := range []string{
			"HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT",
			"HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT",
			"HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT",
		} {
			if got := env.value(key); got != want[i] {
				t.Errorf("%s: %s = %q, want %q", name, key, got, want[i])
			}
		}
	}
}

func TestRelayNamesShareTheInstanceNamespace(t *testing.T) {
	set := relayFixture()
	set.Profiles = append(set.Profiles, Profile{Name: "other", Hub: "wss://other.example/contribute", RegistrationToken: "t"})
	if err := set.AddRelay("acme", Relay{Name: "Other", Backend: "claude", Model: "m"}); !errors.Is(err, ErrInstanceNameTaken) {
		t.Fatalf("relay named like a profile: %v, want ErrInstanceNameTaken", err)
	}
	if err := set.AddRelay("acme", Relay{Name: "r1", Backend: "claude", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := set.AddRelay("other", Relay{Name: "R1", Backend: "claude", Model: "m"}); !errors.Is(err, ErrInstanceNameTaken) {
		t.Fatalf("duplicate relay name: %v", err)
	}
	if err := set.Add(Profile{Name: "r1", Hub: "wss://r.example/contribute"}, false); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("profile named like a relay: %v", err)
	}
	if _, err := set.Rename("other", "R1"); !errors.Is(err, ErrProfileExists) {
		t.Fatalf("rename onto a relay: %v", err)
	}
	if err := set.AddRelay("missing", Relay{Name: "r2", Backend: "claude", Model: "m"}); !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("relay on unknown hive: %v", err)
	}
}

// A second HIVE for a tracked hub URL is still refused; only relays are new.
func TestSecondHubWithTheSameURLIsStillRefused(t *testing.T) {
	set := relayFixture()
	if err := set.AddHub(HubEntry{Name: "commons", URL: "https://hub.example.org"}); err != nil {
		t.Fatal(err)
	}
	if err := set.AddHub(HubEntry{Name: "commons-2", URL: "https://hub.example.org"}); err == nil || !strings.Contains(err.Error(), "already tracked") {
		t.Fatalf("second hub with the same URL: %v", err)
	}
}

func TestValidateRelay(t *testing.T) {
	for _, r := range []Relay{
		{Name: "..", Backend: "claude", Model: "m"},
		{Name: "a b", Backend: "claude", Model: "m"},
		{Name: "r", Model: "m"},
		{Name: "r", Backend: "claude"},
		{Name: "r", Backend: "claude", Model: "m,n"},
		{Name: "r", Backend: "claude", Model: "m", Effort: "extreme"},
	} {
		if err := ValidateRelay(r); err == nil {
			t.Errorf("ValidateRelay(%+v) accepted an invalid relay", r)
		}
	}
	if err := ValidateRelay(Relay{Name: "r.1", Backend: "claude", Model: "m", Effort: "xhigh"}); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateAndRemoveRelay(t *testing.T) {
	set := relayFixture()
	if err := set.AddRelay("acme", Relay{Name: "r", Backend: "claude", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := set.UpdateRelay("R", Relay{Backend: "codex", Model: "gpt", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if _, r := set.FindRelay("r"); r == nil || r.Backend != "codex" || r.Model != "gpt" || r.Effort != "high" {
		t.Fatalf("updated relay = %+v", r)
	}
	removed, hive, err := set.RemoveRelay("r")
	if err != nil || removed.Name != "r" || hive != "acme" || set.Profiles[0].Relays != nil {
		t.Fatalf("RemoveRelay = %+v, %q, %v; relays %v", removed, hive, err, set.Profiles[0].Relays)
	}
	if _, _, err := set.RemoveRelay("r"); !errors.Is(err, ErrRelayNotFound) {
		t.Fatalf("second removal: %v", err)
	}
}

func TestCheckedBackendsUnionsSetupAndRecordedChecks(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	if got, err := base.CheckedBackends(); err != nil || len(got) != 0 {
		t.Fatalf("empty machine: %v, %v", got, err)
	}
	writeEnv(t, base.dir, "AGENT_BACKEND=claude\n")
	if err := os.WriteFile(filepath.Join(base.dir, "checked-backends"), []byte("codex\nclaude\n\nomp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := base.CheckedBackends()
	if err != nil || strings.Join(got, ",") != "claude,codex,omp" {
		t.Fatalf("CheckedBackends = %v, %v", got, err)
	}
}

func TestForgetInstanceCredentialsKeepsLogs(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	dir := base.InstanceDir("R1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"profiles.yml", "contributor.env", "gh-auth.env", "relay-launch.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := base.ForgetInstanceCredentials("r1"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "relay-launch.log" {
		t.Fatalf("instance dir after forget = %v", entries)
	}
}

func TestCheckAdmissionReportsTheHivesRules(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/contribute/check" || r.URL.Query().Get("model") != "small" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"allowed":false,"reason":"model small is not accepted","accepted_models":["opus"],"min_reasoning_effort":"high"}`))
	}))
	defer srv.Close()
	hub := "ws" + strings.TrimPrefix(srv.URL, "http") + "/contribute"
	check, err := CheckAdmission(context.Background(), hub, "tok", "claude", "small", "low", 0)
	if err != nil {
		t.Fatal(err)
	}
	if check.Allowed || !strings.Contains(check.Refusal(), "accepted models: opus") || !strings.Contains(check.Refusal(), "minimum effort: high") {
		t.Fatalf("check = %+v, refusal %q", check, check.Refusal())
	}
}
