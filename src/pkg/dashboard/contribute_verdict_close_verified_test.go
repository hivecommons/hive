package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The reports of hivecommons/hive#27312 and the ones that must keep asking.
func TestVerifiedCloseVerdict(t *testing.T) {
	const repo = "hivecommons/docs"
	open := ghpkg.IssueCloseFacts{State: "open", Labels: []string{"documentation", "approved-direction", "hive/partially-addressed"}, Body: "## Gate proposal\n\n- hivecommons/docs#765: wrong template"}
	// A merged pull request whose body names the issue, in full spelling so a
	// sibling repository's counts too.
	merged := func(repo string, n int) ghpkg.CitedItem {
		return ghpkg.CitedItem{Repo: repo, Number: n, Found: true, PullRequest: true, Merged: true, State: "closed", Title: "Add the claims test", Body: "Refs hivecommons/docs#966."}
	}
	silent := func(repo string, n int) ghpkg.CitedItem {
		c := merged(repo, n)
		c.Body = "Tags the button. Fixes #27293."
		return c
	}
	with := func(edit func(*ghpkg.IssueCloseFacts)) ghpkg.IssueCloseFacts {
		out := open
		out.Labels = append([]string(nil), open.Labels...)
		edit(&out)
		return out
	}
	for _, tc := range []struct {
		name     string
		reason   string
		issue    ghpkg.IssueCloseFacts
		cited    []ghpkg.CitedItem
		evidence string
		refusal  string
	}{
		{name: "two merged pull requests, one in a sibling repository (docs#966)", issue: open,
			cited: []ghpkg.CitedItem{merged(repo, 968), merged("hivecommons/benchmarks", 149)}, evidence: "#968, hivecommons/benchmarks#149"},
		{name: "one of two merged pull requests mentions the issue: enough", issue: open,
			cited: []ghpkg.CitedItem{silent(repo, 967), merged(repo, 968)}, evidence: "#967, #968"},
		{name: "no cited pull request mentions the issue (hive#27300)", issue: open,
			cited: []ghpkg.CitedItem{silent(repo, 967)}, refusal: "none of the pull requests the report names mentions this issue"},
		{name: "a sibling repository's bare number is not this issue", issue: open,
			cited:   []ghpkg.CitedItem{func() ghpkg.CitedItem { c := merged("hivecommons/benchmarks", 149); c.Body = "Refs #966"; return c }()},
			refusal: "none of the pull requests the report names mentions this issue"},
		{name: "an issue the report also mentions is not evidence and does not block", issue: open,
			cited: []ghpkg.CitedItem{merged(repo, 968), {Repo: repo, Number: 765, Found: true, State: "closed"}}, evidence: "#968"},
		{name: "unticked task-list boxes (pluk#752)", issue: with(func(i *ghpkg.IssueCloseFacts) { i.Body = "- [ ] rationguard\n- [ ] promptargs\n- [ ] pluk" }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "3 task-list boxes in the issue are not ticked"},
		{name: "one unticked box", issue: with(func(i *ghpkg.IssueCloseFacts) { i.Body = "- [x] a\n- [ ] b" }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "one task-list box in the issue is not ticked"},
		{name: "needs-human", issue: with(func(i *ghpkg.IssueCloseFacts) { i.Labels = append(i.Labels, "needs-human") }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "the issue wears the needs-human label, which asks for a person"},
		{name: "parked for a decision", issue: with(func(i *ghpkg.IssueCloseFacts) { i.Labels = append(i.Labels, "stage/045-needs-decision") }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "the issue wears the stage/045-needs-decision label, which asks for a person"},
		{name: "on hold", issue: with(func(i *ghpkg.IssueCloseFacts) { i.Labels = append(i.Labels, "hold") }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "the issue wears the hold label, which asks for a person"},
		{name: "the hive's own question label", issue: with(func(i *ghpkg.IssueCloseFacts) { i.Labels = append(i.Labels, "decision-needed") }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "the issue wears the decision-needed label, which asks for a person"},
		{name: "one cited pull request is still open", issue: open,
			cited: []ghpkg.CitedItem{merged(repo, 968), {Repo: repo, Number: 970, Found: true, PullRequest: true, State: "open"}}, refusal: "#970 is still open"},
		{name: "one cited pull request was closed without merging", issue: open,
			cited: []ghpkg.CitedItem{merged(repo, 968), {Repo: repo, Number: 583, Found: true, PullRequest: true, State: "closed"}}, refusal: "#583 was closed without merging"},
		{name: "a pull request in another organization", issue: open,
			cited: []ghpkg.CitedItem{merged("elsewhere/docs", 5)}, refusal: "elsewhere/docs#5 is in another organization"},
		{name: "a number that names nothing", issue: open,
			cited: []ghpkg.CitedItem{{Repo: repo, Number: 99999}}, refusal: "#99999 could not be read"},
		{name: "only issues are cited", issue: open,
			cited: []ghpkg.CitedItem{{Repo: repo, Number: 765, Found: true, State: "closed"}}, refusal: "the report names no merged pull request"},
		{name: "the report says work is left", reason: "merged PR #968 covers the test; what remains is the vexa part", issue: open,
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "the report itself says work is left"},
		{name: "already closed", issue: with(func(i *ghpkg.IssueCloseFacts) { i.State = "closed" }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "the issue is not open"},
		{name: "a pull request is never closed this way", issue: with(func(i *ghpkg.IssueCloseFacts) { i.PullRequest = true }),
			cited: []ghpkg.CitedItem{merged(repo, 968)}, refusal: "it is a pull request, not an issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason := tc.reason
			if reason == "" {
				reason = "merged PR #968 and merged PR hivecommons/benchmarks#149 already resolve this"
			}
			evidence, refusal := verifiedCloseVerdict(repo, 966, reason, tc.issue, tc.cited)
			if got := strings.Join(evidence, ", "); got != tc.evidence || refusal != tc.refusal {
				t.Fatalf("evidence %q refusal %q, want %q / %q", got, refusal, tc.evidence, tc.refusal)
			}
		})
	}
}

// verifiedCloseFake is the forge of one issue and the numbers a report cites.
type verifiedCloseFake struct {
	issue    ghpkg.IssueCloseFacts
	cited    map[string]ghpkg.CitedItem
	closeErr error
	reads    int
	closed   []string
	comments []string
}

func (f *verifiedCloseFake) IssueCloseFacts(context.Context, string, int) (ghpkg.IssueCloseFacts, error) {
	f.reads++
	return f.issue, nil
}

func (f *verifiedCloseFake) CitedItem(_ context.Context, repo string, number int) (ghpkg.CitedItem, error) {
	f.reads++
	item, ok := f.cited[ghpkg.CitedItem{Repo: repo, Number: number}.String()]
	if !ok {
		return ghpkg.CitedItem{Repo: repo, Number: number}, nil
	}
	return item, nil
}

func (f *verifiedCloseFake) CloseVerified(_ context.Context, repo string, number int, comment string) error {
	if f.closeErr != nil {
		return f.closeErr
	}
	f.closed = append(f.closed, ghpkg.CitedItem{Repo: repo, Number: number}.String())
	f.comments = append(f.comments, comment)
	return nil
}

// hivecommons/hive#27300: the fix merged two minutes after the task was handed
// out. The settle check refused it for that and the owner pressed Close.
func TestAVerifiedNothingLeftReportClosesTheIssue(t *testing.T) {
	const report = "Already fixed on `v6` by merged PR #41 (see https://example.test/x and @someone), which landed after the failing run. No further PR is needed."
	forge := func() *verifiedCloseFake {
		return &verifiedCloseFake{issue: ghpkg.IssueCloseFacts{State: "open", Labels: []string{"kind/bug", "ci-failure"}},
			cited: map[string]ghpkg.CitedItem{"myorg/repo1#41": {Repo: "myorg/repo1", Number: 41, Found: true, PullRequest: true, Merged: true, State: "closed", Body: "Fixes #7"}}}
	}
	setup := func(t *testing.T, f *verifiedCloseFake) *ContributeWSHub {
		setupContributeEnv(t)
		// alice is the WS-path reporter: trusted AND GitHub-verified, the
		// proof the self-asserted registration login needs.
		for _, p := range []*ContributorProfile{
			{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted", GitHubVerifiedAt: "2026-12-01T00:00:00Z"},
			{GitHubUsername: "newbie", ContributorID: "c-newbie", TrustTier: "newcomer"},
			{GitHubUsername: "carol", ContributorID: "c-carol", TrustTier: "contributor"},
		} {
			if err := saveContributorProfile(p); err != nil {
				t.Fatal(err)
			}
		}
		s, hub, _ := issueFindingServer(t, &stallFallbackGH{})
		s.deps.GHClient = nil // every forge call goes through the fixture
		hub.verifiedCloseForge = f
		return hub
	}

	t.Run("closes, with the evidence in one comment", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		if got := hub.settleThenCloseVerified("myorg/repo1", 7, report, "", nil, time.Now(), "alice", false); got != verdictDispositionAlreadyDoneClosed {
			t.Fatalf("disposition = %q, want closed", got)
		}
		if len(f.closed) != 1 || f.closed[0] != "myorg/repo1#7" || len(f.comments) != 1 {
			t.Fatalf("closed %v comments %v", f.closed, f.comments)
		}
		c := f.comments[0]
		if !strings.Contains(c, "- #41 is merged") || !strings.Contains(c, "closing this as completed") || !strings.Contains(c, "/reopen") {
			t.Fatalf("comment = %q", c)
		}
		if strings.Contains(c, "@") || strings.ContainsAny(c, "\u2014\u2013") || strings.Contains(c, "http") {
			t.Fatalf("comment carries a mention, a long dash or a worker's link: %q", c)
		}
	})

	t.Run("switched off: nothing is read and nothing is closed", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		off := false
		hub.server.deps.Config.Hub.CloseOnVerifiedReport = &off
		if closed, _ := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false); closed || f.reads != 0 || len(f.closed) != 0 {
			t.Fatalf("closed=%v reads=%d closes=%v with the setting off", closed, f.reads, f.closed)
		}
	})

	t.Run("a label that asks for a person keeps the ask", func(t *testing.T) {
		f := forge()
		f.issue.Labels = append(f.issue.Labels, "needs-human")
		hub := setup(t, f)
		closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false)
		if closed || len(f.closed) != 0 || !strings.Contains(why, "needs-human") {
			t.Fatalf("closed=%v why=%q closes=%v", closed, why, f.closed)
		}
	})

	t.Run("a cited pull request that is not merged keeps the ask", func(t *testing.T) {
		f := forge()
		f.cited["myorg/repo1#41"] = ghpkg.CitedItem{Repo: "myorg/repo1", Number: 41, Found: true, PullRequest: true, State: "open"}
		hub := setup(t, f)
		if closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false); closed || len(f.closed) != 0 || why != "#41 is still open" {
			t.Fatalf("closed=%v why=%q", closed, why)
		}
	})

	t.Run("a report that names no pull request reads nothing", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		if closed, _ := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, "all of it merged", time.Now(), "alice", false); closed || f.reads != 0 {
			t.Fatalf("closed=%v reads=%d", closed, f.reads)
		}
	})

	t.Run("the close gate's refusal keeps the ask", func(t *testing.T) {
		f := forge()
		f.closeErr = errors.New("reporter confirmation required")
		hub := setup(t, f)
		if closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false); closed || !strings.Contains(why, "reporter confirmation required") {
			t.Fatalf("closed=%v why=%q", closed, why)
		}
	})

	t.Run("closed although its comment failed is still closed", func(t *testing.T) {
		f := forge()
		f.closeErr = errors.Join(errVerifiedCloseCommentFailed, errors.New("boom"))
		hub := setup(t, f)
		if closed, _ := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false); !closed {
			t.Fatal("want closed")
		}
	})

	// The settle check refused to record a claim or close when a later run of
	// the issue's referenced check workflow still failed
	// (hivecommons/hive#23245); the verified close holds the same line.
	t.Run("a check run that still fails after the merge keeps the ask", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		hub.issueCheckRunVerifier = func(context.Context, string, int, time.Time) (ghpkg.IssueCheckRunOutcome, error) {
			return ghpkg.IssueCheckRunOutcome{State: ghpkg.IssueCheckRunFailed}, nil
		}
		closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false)
		if closed || len(f.closed) != 0 || !strings.Contains(why, "still failed") {
			t.Fatalf("closed=%v why=%q closes=%v", closed, why, f.closed)
		}
	})

	// A report that the issue closes on the next green run waits for that run
	// instead of closing on the worker's word.
	t.Run("a report that awaits the next green run keeps the ask", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		hub.issueCheckRunVerifier = func(context.Context, string, int, time.Time) (ghpkg.IssueCheckRunOutcome, error) {
			return ghpkg.IssueCheckRunOutcome{State: ghpkg.IssueCheckRunNone}, nil
		}
		closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7,
			"merged PR #41 resolves this; the issue will close on the next green run", time.Now(), "alice", false)
		if closed || len(f.closed) != 0 || !strings.Contains(why, "green run") {
			t.Fatalf("closed=%v why=%q closes=%v", closed, why, f.closed)
		}
	})

	// The close is a settlement: every cited merged pull request is recorded
	// in the claim ledger first, so a reopened issue does not start churn and
	// partial-coverage accounting from nothing (hivecommons/hive#7871).
	t.Run("records one merged claim per cited pull request before closing", func(t *testing.T) {
		f := forge()
		f.cited["myorg/repo1#42"] = ghpkg.CitedItem{Repo: "myorg/repo1", Number: 42, Found: true, PullRequest: true, Merged: true, State: "closed"}
		hub := setup(t, f)
		var recorded []ghpkg.IssueClaim
		hub.server.deps.RecordIssueClaim = func(c ghpkg.IssueClaim) error {
			recorded = append(recorded, c)
			return nil
		}
		const report2 = "merged PR #41 and merged PR #42 already resolve this"
		if got := hub.settleThenCloseVerified("myorg/repo1", 7, report2, "", nil, time.Now(), "alice", false); got != verdictDispositionAlreadyDoneClosed {
			t.Fatalf("disposition = %q, want closed", got)
		}
		if len(recorded) != 2 {
			t.Fatalf("recorded %v, want one claim per cited pull request", recorded)
		}
		for _, c := range recorded {
			if c.Repo != "myorg/repo1" || c.Issue != 7 || !c.MergedPR || c.Source != ghpkg.ClaimSourceVerdict || c.SourceReporter != "alice" ||
				(c.PRNumber != 41 && c.PRNumber != 42) {
				t.Fatalf("claim = %+v", c)
			}
		}
	})

	t.Run("a claim record that fails keeps the ask", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		hub.server.deps.RecordIssueClaim = func(ghpkg.IssueClaim) error { return errors.New("ledger down") }
		closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false)
		if closed || len(f.closed) != 0 || !strings.Contains(why, "recording the claim") {
			t.Fatalf("closed=%v why=%q closes=%v", closed, why, f.closed)
		}
	})

	// The settle check's open-sub-issue hold (verdictHeldForOpenChildren)
	// holds the verified close too: the row keeps the ask.
	t.Run("an open sub-issue keeps the ask", func(t *testing.T) {
		f := forge()
		hub := setup(t, f)
		s := hub.server
		s.statusMu.Lock()
		s.status = &StatusPayload{Repos: []FrontendRepo{{Full: "myorg/repo1",
			ActionableIssues: []any{map[string]any{"number": 7, "children": map[string]any{"total": 2, "completed": 1}}}}}}
		s.statusMu.Unlock()
		closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), "alice", false)
		if closed || len(f.closed) != 0 || !strings.Contains(why, "sub-issue") {
			t.Fatalf("closed=%v why=%q closes=%v", closed, why, f.closed)
		}
	})
}

// Who may trigger the close: the tier table the role floors use, plus the hive
// itself and an owner's account.
func TestVerifiedCloseTrusted(t *testing.T) {
	for _, tc := range []struct {
		name        string
		hive, owner bool
		tier        string
		want        bool
	}{
		{"the hive's own identity", true, false, "", true},
		{"a worker under an owner's account", false, true, "", true},
		{"an owner whose profile says newcomer", false, true, "newcomer", true},
		{"trusted", false, false, "trusted", true},
		{"Trusted, as stored by hand", false, false, " Trusted ", true},
		{"merger", false, false, "merger", true},
		{"contributor", false, false, "contributor", false},
		{"newcomer", false, false, "newcomer", false},
		{"advisor ranks with newcomer in the role floors", false, false, "advisor", false},
		{"revoked", false, false, "revoked", false},
		{"no profile", false, false, "", false},
		{"an unknown tier", false, false, "platinum", false},
	} {
		if got := verifiedCloseTrusted(tc.hive, tc.owner, tc.tier); got != tc.want {
			t.Errorf("%s: trusted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Reporter tier x whether a cited pull request names the issue x the existing
// conditions: only a trusted reporter, a mention and every existing condition
// together close the issue. Every other row keeps the ask. alice and
// owner-login carry the GitHubVerifiedAt proof the WS relay path's
// self-asserted login needs (TestVerifiedCloseNeedsAProvenReporterLogin).
func TestVerifiedCloseNeedsTrustAMentionAndEveryCondition(t *testing.T) {
	const report = "merged PR #41 already covers all of it"
	conditions := []struct {
		name string
		edit func(*verifiedCloseFake)
		ok   bool
	}{
		{"all hold", func(*verifiedCloseFake) {}, true},
		{"needs-human", func(f *verifiedCloseFake) { f.issue.Labels = []string{"needs-human"} }, false},
		{"an unticked box", func(f *verifiedCloseFake) { f.issue.Body = "- [ ] one more" }, false},
		{"the cited pull request is open", func(f *verifiedCloseFake) {
			c := f.cited["myorg/repo1#41"]
			c.Merged, c.State = false, "open"
			f.cited["myorg/repo1#41"] = c
		}, false},
		{"the issue is closed already", func(f *verifiedCloseFake) { f.issue.State = "closed" }, false},
	}
	reporters := []struct {
		login   string
		trusted bool
	}{{"alice", true}, {"owner-login", true}, {"carol", false}, {"newbie", false}, {"stranger", false}, {"", false}}
	for _, who := range reporters {
		for _, mentions := range []bool{true, false} {
			for _, cond := range conditions {
				name := "reporter=" + who.login + " mentions=" + map[bool]string{true: "yes", false: "no"}[mentions] + " " + cond.name
				t.Run(name, func(t *testing.T) {
					setupContributeEnv(t)
					for _, p := range []*ContributorProfile{
						{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted", GitHubVerifiedAt: "2026-12-01T00:00:00Z"},
						{GitHubUsername: "owner-login", ContributorID: "c-owner-login", GitHubVerifiedAt: "2026-12-01T00:00:00Z"},
						{GitHubUsername: "newbie", ContributorID: "c-newbie", TrustTier: "newcomer"},
						{GitHubUsername: "carol", ContributorID: "c-carol", TrustTier: "contributor"},
					} {
						if err := saveContributorProfile(p); err != nil {
							t.Fatal(err)
						}
					}
					body := "Tags a button. Fixes #99."
					if mentions {
						body = "Fixes #7"
					}
					f := &verifiedCloseFake{issue: ghpkg.IssueCloseFacts{State: "open", Labels: []string{"kind/bug"}},
						cited: map[string]ghpkg.CitedItem{"myorg/repo1#41": {Repo: "myorg/repo1", Number: 41, Found: true, PullRequest: true, Merged: true, State: "closed", Body: body}}}
					cond.edit(f)
					s, hub, _ := issueFindingServer(t, &stallFallbackGH{})
					s.deps.GHClient = nil
					s.deps.Config.Dashboard.AuthorizedUsers = []string{"owner-login"}
					hub.verifiedCloseForge = f
					want := who.trusted && mentions && cond.ok
					closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), who.login, false)
					if closed != want || (len(f.closed) == 1) != want {
						t.Fatalf("closed=%v (forge closes %v, why %q), want %v", closed, f.closed, why, want)
					}
					if !who.trusted && f.reads != 0 {
						t.Fatalf("an untrusted report cost %d forge reads", f.reads)
					}
					if !want && why == "" {
						t.Fatal("no reason given for keeping the ask")
					}
				})
			}
		}
	}
}

// The login a report comes as must be a proven identity before any branch of
// the trust rule runs. The WS relay path hands the close a username that is
// self-asserted at the unauthenticated register endpoint, so without a proof
// anybody could register an owner's login — or the hive's own — and close
// issues with a well-cited report. There the proof is the profile's
// GitHubVerifiedAt; the lane release path's login was resolved by the server
// (resolveVerifiedContributorIdentity) and needs no profile.
func TestVerifiedCloseNeedsAProvenReporterLogin(t *testing.T) {
	const report = "merged PR #41 already covers all of it"
	cases := []struct {
		name    string
		login   string
		profile *ContributorProfile // nil: no profile on disk
		proven  bool                // the server resolved the login itself
		owner   bool                // dashboard.authorized_users names the login
		want    bool
	}{
		{name: "a trusted tier whose login is only self-asserted keeps the ask", login: "alice",
			profile: &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted"}},
		{name: "an owner's login that was only self-asserted keeps the ask", login: "owner-login", owner: true,
			profile: &ContributorProfile{GitHubUsername: "owner-login", ContributorID: "c-owner"}},
		{name: "a trusted tier that proved its login with GitHubVerifiedAt closes", login: "alice",
			profile: &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted", GitHubVerifiedAt: "2026-12-01T00:00:00Z"},
			want:    true},
		{name: "an owner's login that proved it with GitHubVerifiedAt closes", login: "owner-login", owner: true,
			profile: &ContributorProfile{GitHubUsername: "owner-login", ContributorID: "c-owner", GitHubVerifiedAt: "2026-12-01T00:00:00Z"},
			want:    true},
		{name: "a server-resolved owner's login needs no profile", login: "owner-login", owner: true, proven: true, want: true},
		{name: "a server-resolved stranger is still not trusted", login: "stranger", proven: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupContributeEnv(t)
			if tc.profile != nil {
				if err := saveContributorProfile(tc.profile); err != nil {
					t.Fatal(err)
				}
			}
			f := &verifiedCloseFake{issue: ghpkg.IssueCloseFacts{State: "open", Labels: []string{"kind/bug"}},
				cited: map[string]ghpkg.CitedItem{"myorg/repo1#41": {Repo: "myorg/repo1", Number: 41, Found: true, PullRequest: true, Merged: true, State: "closed", Body: "Fixes #7"}}}
			s, hub, _ := issueFindingServer(t, &stallFallbackGH{})
			s.deps.GHClient = nil
			if tc.owner {
				s.deps.Config.Dashboard.AuthorizedUsers = []string{"owner-login"}
			}
			hub.verifiedCloseForge = f
			closed, why := hub.closeIssueOnVerifiedReport("myorg/repo1", 7, report, time.Now(), tc.login, tc.proven)
			if closed != tc.want || (len(f.closed) == 1) != tc.want {
				t.Fatalf("closed=%v (forge closes %v, why %q), want %v", closed, f.closed, why, tc.want)
			}
			if !tc.want && f.reads != 0 {
				t.Fatalf("an unproven report cost %d forge reads", f.reads)
			}
			if !tc.want && why == "" {
				t.Fatal("no reason given for keeping the ask")
			}
		})
	}
}
