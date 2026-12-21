package dashboard

import (
	"io"
	"log/slog"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25717: a contributor relay that opened its PR with the
// hive's App token has the App bot as the PR author. Every such completion was
// booked idle with "PR author \"hivecommons-hive[bot]\" does not match
// contributor". acceptRelayAppTokenPR counts the PR when it is the task's own,
// and leaves every other unverified PR alone.
func TestAcceptRelayAppTokenPR(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := ghpkg.NewClientForTest("http://127.0.0.1:1", "hivecommons", []string{"hive"}, logger)
	client.SetAppBotLogin("hivecommons-hive[bot]")
	// The hive's own lane opened hivecommons/hive#99.
	client.SetRelayOpenedPRLookup(func(repo string, n int) bool { return repo == "hivecommons/hive" && n == 99 })
	hub := &ContributeWSHub{logger: logger, server: &Server{deps: &Dependencies{GHClient: client}}}

	assigned := time.Date(2026, 12, 20, 22, 58, 34, 0, time.UTC)
	task := &WSTaskAssign{Kind: "issue", Repo: "hivecommons/hive", Number: 25715}
	const url = "https://github.com/hivecommons/hive/pull/25716"
	relayPR := func() ghpkg.PRVerification {
		return ghpkg.PRVerification{
			Reason:         `PR author "hivecommons-hive[bot]" does not match contributor "clubanderson"`,
			AuthorMismatch: true,
			Author:         "hivecommons-hive[bot]",
			BaseRepo:       "hivecommons/hive",
			Title:          "🐛 dashboard: stop showing a no-PR run as a green completed in Live activity",
			Body:           "Fixes #25715.",
			HeadRef:        "scanner/25715-feed-verdict",
			CreatedAt:      assigned.Add(7 * time.Minute),
		}
	}

	got := hub.acceptRelayAppTokenPR(task, relayPR(), url, assigned)
	if !got.Verified || got.AuthorMismatch || got.Reason != "" {
		t.Fatalf("the relay's own App-token PR: Verified=%v AuthorMismatch=%v Reason=%q; want verified with no reason", got.Verified, got.AuthorMismatch, got.Reason)
	}

	for _, tc := range []struct {
		name     string
		task     *WSTaskAssign
		url      string
		assigned time.Time
		edit     func(*ghpkg.PRVerification)
	}{
		{"another author", task, url, assigned, func(p *ghpkg.PRVerification) { p.Author = "mallory" }},
		{"another bot", task, url, assigned, func(p *ghpkg.PRVerification) { p.Author = "dependabot[bot]" }},
		{"base repo failed, not the author", task, url, assigned, func(p *ghpkg.PRVerification) { p.AuthorMismatch = false }},
		{"opened before the task", task, url, assigned, func(p *ghpkg.PRVerification) { p.CreatedAt = assigned.Add(-time.Hour) }},
		{"no creation time", task, url, assigned, func(p *ghpkg.PRVerification) { p.CreatedAt = time.Time{} }},
		{"no assignment time", task, url, time.Time{}, func(*ghpkg.PRVerification) {}},
		{"names another issue", task, url, assigned, func(p *ghpkg.PRVerification) {
			p.Title, p.Body, p.HeadRef = "fix something", "Fixes #25700.", "scanner/fix-25700"
		}},
		{"a hive lane's PR", task, "https://github.com/hivecommons/hive/pull/99", assigned, func(*ghpkg.PRVerification) {}},
		{"unparseable URL", task, "not a url", assigned, func(*ghpkg.PRVerification) {}},
		{"not an issue task", &WSTaskAssign{Kind: "fix-pr", Repo: "hivecommons/hive", Number: 25715}, url, assigned, func(*ghpkg.PRVerification) {}},
		{"not a GitHub task", &WSTaskAssign{Kind: "issue", Repo: "hivecommons/hive", Number: 25715, SourceType: "forgejo"}, url, assigned, func(*ghpkg.PRVerification) {}},
	} {
		pr := relayPR()
		tc.edit(&pr)
		if got := hub.acceptRelayAppTokenPR(tc.task, pr, tc.url, tc.assigned); got.Verified {
			t.Errorf("%s: verified; want the PR left unverified", tc.name)
		}
	}

	// A hive whose App bot login is unknown verifies nothing this way.
	noBot := ghpkg.NewClientForTest("http://127.0.0.1:1", "hivecommons", []string{"hive"}, logger)
	noBotHub := &ContributeWSHub{logger: logger, server: &Server{deps: &Dependencies{GHClient: noBot}}}
	if noBotHub.acceptRelayAppTokenPR(task, relayPR(), url, assigned).Verified {
		t.Error("no App bot login: verified; want unverified")
	}
	// No GitHub client, or no hub, verifies nothing.
	if (&ContributeWSHub{logger: logger, server: &Server{deps: &Dependencies{}}}).acceptRelayAppTokenPR(task, relayPR(), url, assigned).Verified {
		t.Error("no GitHub client: verified; want unverified")
	}
	var nilHub *ContributeWSHub
	if nilHub.acceptRelayAppTokenPR(task, relayPR(), url, assigned).Verified {
		t.Error("nil hub: verified; want unverified")
	}
}
