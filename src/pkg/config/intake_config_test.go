package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func yes() *bool { v := true; return &v }

// A fully configured block resolves to enabled with the project binding
// filled from the hive's project.
func TestResolveIntakeDiscordProjectBinding(t *testing.T) {
	st := ResolveIntakeDiscord(IntakeDiscordConfig{
		Enabled:   yes(),
		Operators: []string{"600000000000000001"},
		Channels:  []IntakeChannelBinding{{ChannelID: "200000000000000001", Project: yes()}},
	}, &ProjectConfig{Name: "example", Org: "example", PrimaryRepo: "example/hive"}, func(string) string { return "" })
	if !st.Requested || !st.Enabled {
		t.Fatalf("requested=%v enabled=%v problem=%q", st.Requested, st.Enabled, st.Problem)
	}
	if len(st.Channels) != 1 || st.Channels[0].Repo != "example/hive" {
		t.Fatalf("channels = %+v, want the project's primary repo", st.Channels)
	}
	if st.Channels[0].ProjectName != "example" {
		t.Errorf("project name = %q, want example", st.Channels[0].ProjectName)
	}
	if st.TitlePrefix != DefaultIntakeTitlePrefix || st.StoreFile != DefaultIntakeStoreFile || st.BotTokenFile != DefaultIntakeDiscordBotTokenFile {
		t.Errorf("defaults not applied: %+v", st)
	}
	if len(st.Labels) != 3 || st.Labels[0] != "triage/accepted" {
		t.Errorf("default labels = %v", st.Labels)
	}
}

// Every misconfiguration names the missing key, so the operator knows what
// to set, and the intake stays off (fail closed).
func TestResolveIntakeDiscordValidation(t *testing.T) {
	project := &ProjectConfig{Name: "example", Org: "example", PrimaryRepo: "example/hive"}
	cases := []struct {
		name    string
		cfg     IntakeDiscordConfig
		project *ProjectConfig
		want    string
	}{
		{"no operators", IntakeDiscordConfig{Enabled: yes(), Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "example/hive"}}}, project, "intake.discord.operators is not set"},
		{"bad operator", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"alice"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "example/hive"}}}, project, "intake.discord.operators holds a value that is not a Discord user id"},
		{"no channels", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}}, project, "intake.discord.channels is not set"},
		{"bad channel id", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "not-an-id", Repo: "example/hive"}}}, project, "channels[0].channel_id is not a Discord channel id"},
		{"no target", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001"}}}, project, "channels[0] sets neither repo nor project"},
		{"both targets", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "example/hive", Project: yes()}}}, project, "channels[0] sets both repo and project"},
		{"bad repo shape", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "https://github.com/x/y"}}}, project, "channels[0].repo is not a repository name"},
		{"project without primary", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Project: yes()}}}, nil, "channels[0].project is set but project.primary_repo is not"},
		{"relative store", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "example/hive"}}, StoreFile: "ledger.json"}, project, "intake.discord.store_file must be an absolute path"},
		{"token outside", IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"}, Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "example/hive"}}, BotTokenFile: "/etc/passwd"}, project, "intake.discord.bot_token_file is outside the allowed secret dirs"},
	}
	for _, c := range cases {
		st := ResolveIntakeDiscord(c.cfg, c.project, func(string) string { return "" })
		if st.Enabled {
			t.Errorf("%s: enabled with problem %q", c.name, st.Problem)
		}
		if st.Problem == "" || !strings.Contains(st.Problem, c.want) {
			t.Errorf("%s: problem = %q, want it to name %q", c.name, st.Problem, c.want)
		}
	}
}

// Off by default: an absent block requests nothing and opens no connection.
func TestResolveIntakeDiscordOffByDefault(t *testing.T) {
	st := ResolveIntakeDiscord(IntakeDiscordConfig{}, nil, func(string) string { return "" })
	if st.Requested || st.Enabled {
		t.Fatalf("absent block resolved to requested=%v enabled=%v", st.Requested, st.Enabled)
	}
	if st.Problem != "" {
		t.Errorf("off block carries a problem: %q", st.Problem)
	}
}

// Env overrides win over the YAML block.
func TestResolveIntakeDiscordEnvOverrides(t *testing.T) {
	cfg := IntakeDiscordConfig{Enabled: yes(), Operators: []string{"600000000000000001"},
		Channels: []IntakeChannelBinding{{ChannelID: "200000000000000001", Repo: "example/hive"}}}
	env := map[string]string{EnvIntakeDiscordOperators: "600000000000000009"}
	st := ResolveIntakeDiscord(cfg, nil, func(k string) string { return env[k] })
	if len(st.Operators) != 1 || st.Operators[0] != "600000000000000009" {
		t.Errorf("operators = %v, want the env override", st.Operators)
	}
}

// The token loader reads only inside the allowed secret dirs and never
// returns the token in an error.
func TestLoadIntakeDiscordBotToken(t *testing.T) {
	dir := t.TempDir()
	restore := SetSecretFileRootsForTest(dir)
	defer restore()
	path := filepath.Join(dir, "intake_test_token")
	if err := os.WriteFile(path, []byte("  token-value \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadIntakeDiscordBotToken(context.Background(), path)
	if err != nil || got != "token-value" {
		t.Errorf("load = %q, %v", got, err)
	}
	if _, err := LoadIntakeDiscordBotToken(context.Background(), "/tmp/definitely-not-allowed"); err == nil {
		t.Errorf("load outside the allowed dirs succeeded")
	}
}
