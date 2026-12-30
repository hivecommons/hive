package github

import (
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// Red team S01: the hive's own comments (hold notices, claims, lift notes) are
// trusted only when the author is exactly the App bot login. Every look-alike
// and every missing value must fail closed, or an untrusted commenter could
// pose as the hive and satisfy a merge gate.
func TestRedTeamTrustedAppBotCommentAuthorFailsClosed(t *testing.T) {
	const bot = "example-hive[bot]"
	commentBy := func(login string) *gh.IssueComment {
		return &gh.IssueComment{User: &gh.User{Login: gh.Ptr(login)}}
	}

	cases := []struct {
		name    string
		client  *Client
		comment *gh.IssueComment
		want    bool
	}{
		{"exact bot login is trusted", &Client{appBotLogin: bot}, commentBy(bot), true},
		{"login case differs only (GitHub logins are case-insensitive)", &Client{appBotLogin: bot}, commentBy("Example-Hive[bot]"), true},
		{"nil client", nil, commentBy(bot), false},
		{"nil comment", &Client{appBotLogin: bot}, nil, false},
		{"comment without user", &Client{appBotLogin: bot}, &gh.IssueComment{}, false},
		{"bot login not configured, empty author", &Client{}, &gh.IssueComment{}, false},
		{"bot login not configured, empty login string", &Client{}, commentBy(""), false},
		{"bot login blank, blank author", &Client{appBotLogin: "   "}, commentBy("   "), false},
		{"human account with the bot name minus the suffix", &Client{appBotLogin: bot}, commentBy("example-hive"), false},
		{"human account with a suffix appended", &Client{appBotLogin: bot}, commentBy(bot + "-2"), false},
		{"human account with a prefix prepended", &Client{appBotLogin: bot}, commentBy("x-" + bot), false},
		{"another app bot", &Client{appBotLogin: bot}, commentBy("other-app[bot]"), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.client.isTrustedAppBotCommentAuthor(tc.comment); got != tc.want {
				t.Fatalf("isTrustedAppBotCommentAuthor = %v, want %v", got, tc.want)
			}
		})
	}
}
