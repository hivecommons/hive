package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// Red team S01: a hold lift counts as the hive's own only when the actor is
// one of the hive's accounts. Look-alike logins and missing values must fail
// closed, or an outside account could pose as the hive and have its lift or
// approval treated as machine-authored.
func TestRedTeamIsHiveAccountFailsClosed(t *testing.T) {
	const bot = "example-hive[bot]"
	userOf := func(login string) *gh.User { return &gh.User{Login: gh.Ptr(login)} }

	cases := []struct {
		name   string
		client *Client
		user   *gh.User
		want   bool
	}{
		{"exact bot login", &Client{appBotLogin: bot}, userOf(bot), true},
		{"login case differs only", &Client{appBotLogin: bot}, userOf("Example-Hive[bot]"), true},
		{"nil client", nil, userOf(bot), false},
		{"nil user", &Client{appBotLogin: bot}, nil, false},
		{"user without login", &Client{appBotLogin: bot}, &gh.User{}, false},
		{"blank login", &Client{appBotLogin: bot}, userOf("   "), false},
		{"nothing configured", &Client{}, userOf(bot), false},
		{"bot name without the suffix", &Client{appBotLogin: bot}, userOf("example-hive"), false},
		{"suffix appended", &Client{appBotLogin: bot}, userOf(bot + "-2"), false},
		{"prefix prepended", &Client{appBotLogin: bot}, userOf("x-" + bot), false},
		{"another app bot", &Client{appBotLogin: bot}, userOf("other-app[bot]"), false},
		{"human with a bot-typed account is not thereby the hive", &Client{appBotLogin: bot}, &gh.User{Login: gh.Ptr("someone"), Type: gh.Ptr("Bot")}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.client.isHiveAccount(tc.user); got != tc.want {
				t.Fatalf("isHiveAccount = %v, want %v", got, tc.want)
			}
		})
	}
}
