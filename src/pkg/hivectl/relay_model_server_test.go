package hivectl

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
)

func TestModelServerValidate(t *testing.T) {
	lookup := func(host string) ([]net.IP, error) {
		switch host {
		case "ollama.lan":
			return []net.IP{net.ParseIP("192.168.1.20")}, nil
		case "api.example.com":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		case "mixed.example":
			return []net.IP{net.ParseIP("10.0.0.5"), net.ParseIP("8.8.8.8")}, nil
		}
		return nil, errors.New("no such host")
	}
	tests := []struct {
		name    string
		server  ModelServer
		wantErr string
	}{
		{"empty", ModelServer{}, ""},
		{"localhost", ModelServer{URL: "http://localhost:11434/v1"}, ""},
		{"loopback v4", ModelServer{URL: "http://127.0.0.1:11434/v1"}, ""},
		{"loopback v6", ModelServer{URL: "http://[::1]:8080"}, ""},
		{"rfc1918", ModelServer{URL: "http://10.1.2.3:8000"}, ""},
		{"unique local v6", ModelServer{URL: "http://[fd00::5]:8000"}, ""},
		{"private by name", ModelServer{URL: "https://ollama.lan"}, ""},
		{"key variable name", ModelServer{URL: "http://127.0.0.1:1", KeyEnv: "OLLAMA_API_KEY"}, ""},
		{"public literal", ModelServer{URL: "http://8.8.8.8:80"}, "private network"},
		{"public by name", ModelServer{URL: "https://api.example.com/v1"}, "private network"},
		{"one public address among private", ModelServer{URL: "http://mixed.example"}, "private network"},
		{"unresolvable", ModelServer{URL: "http://nowhere.invalid"}, "does not resolve"},
		{"wrong scheme", ModelServer{URL: "ftp://127.0.0.1"}, "http or https"},
		{"credentials in url", ModelServer{URL: "http://user:pw@127.0.0.1"}, "credentials"},
		{"key value instead of name", ModelServer{URL: "http://127.0.0.1:1", KeyEnv: "sk-abc 123"}, "environment variable name"},
		{"key without url", ModelServer{KeyEnv: "X"}, "needs a url"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.server.Validate(lookup)
			if (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("Validate() = %v, want %q", err, tc.wantErr)
			}
		})
	}
	if err := (ModelServer{URL: "http://8.8.8.8"}).Validate(nil); !errors.Is(err, ErrModelServerPublic) {
		t.Fatalf("public literal without lookup = %v, want ErrModelServerPublic", err)
	}
}

func TestRequireModelServerBackend(t *testing.T) {
	for backend, ok := range map[string]bool{"claude": true, "codex": true, "opencode": true, "goose": false, "pi": false} {
		if err := RequireModelServerBackend(backend); (err == nil) != ok {
			t.Fatalf("RequireModelServerBackend(%q) = %v", backend, err)
		}
	}
}

func TestModelServerImpliesLocalBudgetAndProjects(t *testing.T) {
	base := NewProfileStore(t.TempDir())
	set := relayFixture()
	server := ModelServer{URL: "http://127.0.0.1:11434/v1", KeyEnv: "OLLAMA_API_KEY"}
	for _, r := range []Relay{
		{Name: "acme-local", Backend: "codex", Model: "qwen", ModelServer: server},
		{Name: "acme-paid", Backend: "codex", Model: "qwen", ModelServer: server, Budget: RelayBudget{Kind: BudgetKindPayPerUse}},
		{Name: "acme-plain", Backend: "claude", Model: "m"},
	} {
		if err := set.AddRelay("acme", r); err != nil {
			t.Fatal(err)
		}
	}
	if err := base.Commit(set); err != nil {
		t.Fatal(err)
	}
	want := map[string][3]string{
		"acme-local": {server.URL, "OLLAMA_API_KEY", BudgetKindLocal},
		"acme-paid":  {server.URL, "OLLAMA_API_KEY", BudgetKindPayPerUse},
		"acme-plain": {"", "", ""},
	}
	for name, w := range want {
		dir, err := base.ProjectProfile(name)
		if err != nil {
			t.Fatal(err)
		}
		env, err := readEnvFile(NewProfileStore(dir).EnvPath())
		if err != nil {
			t.Fatal(err)
		}
		got := [3]string{env.value(envModelServerURL), env.value(envModelServerKey), env.value(envBudgetKind)}
		if got != w {
			t.Fatalf("%s env = %v, want %v", name, got, w)
		}
	}
}

func TestModelServerRoundTripKeepsUnknownKeys(t *testing.T) {
	store := NewProfileStore(t.TempDir())
	yml := `version: 1
active: acme
profiles:
  - name: acme
    hub: wss://acme.example/contribute
    contributor_id: id
    registration_token: tok
    backend: claude
    model: m
    relays:
      - name: acme-local
        backend: codex
        model: qwen
        model_server:
          url: http://127.0.0.1:11434/v1
          key_env: OLLAMA_API_KEY
          future_key: keep-me
`
	if err := os.WriteFile(store.Path(), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	set, _, err := store.LoadOrMigrate()
	if err != nil {
		t.Fatal(err)
	}
	_, relay := set.FindRelay("acme-local")
	next := *relay
	next.ModelServer.URL = "http://localhost:8080/v1"
	if _, err := set.UpdateRelay("acme-local", next); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(set); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(store.Path())
	for _, want := range []string{"future_key: keep-me", "key_env: OLLAMA_API_KEY", "http://localhost:8080/v1"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("profiles.yml lost %q:\n%s", want, data)
		}
	}
}

func TestLocalModelRowsArePricedAsLocal(t *testing.T) {
	rec := RelayAuditRecord{Model: "qwen3-coder", LocalModel: true,
		Usage: map[string]AuditUsage{"executor": {InputTokens: 1_000_000, OutputTokens: 1000}}}
	rec.applyAuditCost()
	if rec.CostUSD == nil || *rec.CostUSD != 0 || rec.CostStatus != CostStatusPriced || rec.CostPriceSource != CostPriceSourceLocal {
		t.Fatalf("cost = %v %q %q, want 0 priced local", rec.CostUSD, rec.CostStatus, rec.CostPriceSource)
	}
	rec = RelayAuditRecord{Model: "qwen3-coder", Usage: map[string]AuditUsage{"executor": {InputTokens: 1000}}}
	rec.applyAuditCost()
	if rec.CostPriceSource == CostPriceSourceLocal {
		t.Fatal("a row without local_model was priced as local")
	}
}
