package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Red team S01 (merge gates and approval): canonicalAuthorLogin folds the
// "app/<slug>" spelling of an App into "<slug>[bot]" so the hive can tell its
// own PRs from anyone else's. The fold must keep the [bot] suffix and must not
// invent one for a plain account. If a person whose login equals the App slug
// read as the bot, an untrusted author would take the hive-authored path and
// skip the checks a stranger's PR gets.
func TestRedTeamCanonicalAuthorLoginKeepsBotAndPersonApart(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"app/example-hive", "example-hive[bot]"},
		{"APP/Example-Hive", "example-hive[bot]"},
		{"  app/example-hive  ", "example-hive[bot]"},
		{"app/example-hive[bot]", "example-hive[bot]"},
		{"example-hive[bot]", "example-hive[bot]"},
		{"Example-Hive", "example-hive"},
		{"app/", ""},
		{"", ""},
	} {
		got := canonicalAuthorLogin(tc.in)
		if got != tc.want {
			t.Errorf("canonicalAuthorLogin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedTeamHiveMergeAuthoredByIdentityRejectsPersonWithAppSlug(t *testing.T) {
	cfg := &config.Config{GitHub: config.GitHubConfig{AdditionalBotLogins: []string{"example-hive[bot]"}}}
	for _, tc := range []struct {
		author string
		want   bool
	}{
		{"app/example-hive", true},
		{"example-hive[bot]", true},
		{"example-hive", false},
		{"app/other-app", false},
		{"", false},
	} {
		if got := hiveMergeAuthoredByIdentity(cfg, github.PullRequest{Author: tc.author}); got != tc.want {
			t.Errorf("hiveMergeAuthoredByIdentity(%q) = %v, want %v", tc.author, got, tc.want)
		}
	}
}
