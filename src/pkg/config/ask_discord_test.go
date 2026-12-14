package config

import (
	"strings"
	"testing"
)

func TestResolveAskDiscord(t *testing.T) {
	yes := true
	const ch = "123456789012345678"
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	if s := ResolveAskDiscord(AskDiscordConfig{ChannelIDs: []string{ch}}, nil); s.Requested || s.Enabled || s.Problem != "" {
		t.Fatalf("off by default: %+v", s)
	}
	s := ResolveAskDiscord(AskDiscordConfig{Enabled: &yes, ChannelIDs: []string{ch, " " + ch}}, nil)
	if !s.Enabled || len(s.ChannelIDs) != 1 || s.BotTokenFile != DefaultAskDiscordBotTokenFile || s.ChannelPerHour != DefaultAskDiscordChannelPerHour {
		t.Fatalf("defaults: %+v", s)
	}
	s = ResolveAskDiscord(AskDiscordConfig{}, env(map[string]string{
		EnvAskDiscordEnabled: "true", EnvAskDiscordChannelIDs: ch + ",223456789012345678", EnvAskDiscordChannelPerHour: "7",
	}))
	if !s.Enabled || len(s.ChannelIDs) != 2 || s.ChannelPerHour != 7 {
		t.Fatalf("env: %+v", s)
	}
	for name, c := range map[string]AskDiscordConfig{
		"no channels":     {Enabled: &yes},
		"not a snowflake": {Enabled: &yes, ChannelIDs: []string{"general"}},
		"bad escalation":  {Enabled: &yes, ChannelIDs: []string{ch}, EscalationChannelID: "mods"},
		"token outside":   {Enabled: &yes, ChannelIDs: []string{ch}, BotTokenFile: "/etc/passwd"},
	} {
		s := ResolveAskDiscord(c, nil)
		if !s.Requested || s.Enabled || s.Problem == "" || strings.Contains(s.Problem, "general") || strings.Contains(s.Problem, "mods") {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
