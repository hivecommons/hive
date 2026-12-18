package config

import (
	"strings"
	"testing"
)

func intakeConfig(bindings ...IssueIntakeBinding) *Config {
	return &Config{
		Project:       ProjectConfig{Org: "acme", PrimaryRepo: "widgets", IssueFilter: IssueFilterConfig{RequireLabels: []string{"triage/accepted"}}},
		Notifications: NotificationsConfig{Discord: &DiscordConfig{IssueIntake: bindings}},
	}
}

func TestIssueIntakeBindings_DefaultsFromProject(t *testing.T) {
	cfg := intakeConfig(IssueIntakeBinding{ChannelID: " 123 "})
	got, err := cfg.IssueIntakeBindings()
	if err != nil {
		t.Fatalf("IssueIntakeBindings: %v", err)
	}
	b, ok := got["123"]
	if !ok {
		t.Fatalf("binding keyed by trimmed channel id missing: %v", got)
	}
	if b.Repo != "acme/widgets" {
		t.Errorf("repo = %q, want the org-qualified primary repo", b.Repo)
	}
	if len(b.Labels) != 1 || b.Labels[0] != "triage/accepted" {
		t.Errorf("labels = %v, want the project's require_labels", b.Labels)
	}
}

func TestIssueIntakeBindings_ExplicitRepoAndLabels(t *testing.T) {
	cfg := intakeConfig(IssueIntakeBinding{ChannelID: "1", Repo: "other/repo", Labels: []string{"kind/idea", " "}})
	got, err := cfg.IssueIntakeBindings()
	if err != nil {
		t.Fatal(err)
	}
	if b := got["1"]; b.Repo != "other/repo" || len(b.Labels) != 1 || b.Labels[0] != "kind/idea" {
		t.Errorf("binding = %+v", b)
	}
}

func TestIssueIntakeBindings_ErrorsNameTheMissingKey(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		want string
	}{
		{"missing channel", intakeConfig(IssueIntakeBinding{Repo: "a/b"}), "notifications.discord.issue_intake[0].channel_id is required"},
		{"duplicate channel", intakeConfig(IssueIntakeBinding{ChannelID: "1"}, IssueIntakeBinding{ChannelID: "1"}), "notifications.discord.issue_intake[1].channel_id"},
		{"bad repo", intakeConfig(IssueIntakeBinding{ChannelID: "1", Repo: "https://github.com/a/b"}), "notifications.discord.issue_intake[0].repo"},
	}
	noPrimary := intakeConfig(IssueIntakeBinding{ChannelID: "1"})
	noPrimary.Project.PrimaryRepo = ""
	cases = append(cases, struct {
		name string
		cfg  *Config
		want string
	}{"no repo and no primary", noPrimary, "notifications.discord.issue_intake[0].repo is required"})

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := c.cfg.IssueIntakeBindings()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to name %q", err, c.want)
			}
			if verr := c.cfg.validateIssueIntake(); verr == nil {
				t.Fatal("validateIssueIntake accepted a binding IssueIntakeBindings refuses")
			}
		})
	}
}

func TestIssueIntakeBindings_OffByDefault(t *testing.T) {
	for _, cfg := range []*Config{nil, {}, {Notifications: NotificationsConfig{Discord: &DiscordConfig{}}}} {
		got, err := cfg.IssueIntakeBindings()
		if err != nil || len(got) != 0 {
			t.Fatalf("empty config: got %v, %v", got, err)
		}
	}
}
