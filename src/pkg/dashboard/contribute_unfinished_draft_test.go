package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The body a relay task's draft has: the gh wrapper's identity footer is its
// last block. The footer is matched with or without its leading emoji.
const unfinishedDraftTestBody = "Fixes #101. Draft: tests are still being run, see the issue's How to test steps.\n\n---\n**Hive Agent**: `contributor` | **SHA:** `abc1234`"

// unfinishedDraftTestFacts is draft pull request #202 as an ended relay task
// left it: on a branch of myorg/repo1 itself, with the prow WIP label.
func unfinishedDraftTestFacts(updated time.Time) unfinishedDraftFacts {
	return unfinishedDraftFacts{
		Open: true, Draft: true,
		HeadRepo: "myorg/repo1", BaseRepo: "myorg/repo1", HeadRef: "fix-101-test-first",
		Body:      unfinishedDraftTestBody,
		Labels:    []string{"do-not-merge/work-in-progress", "size/M"},
		URL:       "https://github.com/myorg/repo1/pull/202",
		UpdatedAt: updated,
	}
}

// unfinishedDraftTestHub is a hub with one actionable issue, myorg/repo1#101,
// whose only ledger claim is the never-merge claim of draft #202: the state
// the seven issues of hivecommons/hive#26549 were in. reads counts the
// draft reads.
func unfinishedDraftTestHub(t *testing.T, facts unfinishedDraftFacts) (*ContributeWSHub, *int) {
	t.Helper()
	hub, s := covK2Hub(t)
	oneActionableIssue(s)
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if number != 101 {
			return ghpkg.IssueClaim{}, false
		}
		return ghpkg.IssueClaim{Repo: "myorg/repo1", Issue: 101, PRRepo: "myorg/repo1", PRNumber: 202,
			PRURL: "https://github.com/myorg/repo1/pull/202", PRAuthor: "hive[bot]", PRState: ghpkg.PRStateOpen,
			Closing: true, NeverMerges: true}, true
	}
	reads := 0
	hub.unfinishedDraftHook = func(_ context.Context, repo string, number int) (unfinishedDraftFacts, error) {
		reads++
		if repo != "myorg/repo1" || number != 202 {
			t.Errorf("draft read for %s#%d, want myorg/repo1#202", repo, number)
		}
		return facts, nil
	}
	return hub, &reads
}

// unfinishedDraftTestRelay is a connected relay. The test hub has no GitHub
// client, so contributorCanPush is true only for the repository owner
// ("myorg") and false for every other login.
func unfinishedDraftTestRelay(login, id string) *ContributorConnection {
	return &ContributorConnection{
		profile:    &ContributorProfile{GitHubUsername: login, ContributorID: id, TrustTier: "trusted"},
		cliBackend: "claude",
	}
}

func unfinishedDraftTestType(msg *WSMessage) string {
	if msg == nil {
		return "<nil>"
	}
	return msg.Type
}

// The incident: the issue is handed out again, and the worker must be told
// to finish draft #202 on its branch instead of starting fresh work.
func TestUnfinishedDraft_QuietTaskDraftIsHandedOutAsFinishThisPR(t *testing.T) {
	hub, _ := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
	msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
	if got := unfinishedDraftTestType(msg); got != "task_assign" {
		t.Fatalf("issue 101 has a quiet unfinished task draft and the relay can push: got %s, want task_assign", got)
	}
	for _, want := range []string{
		"UNFINISHED DRAFT PULL REQUEST",
		"draft pull request #202 (https://github.com/myorg/repo1/pull/202)",
		"branch 'fix-101-test-first' of myorg/repo1",
		"gh pr checkout 202 --repo myorg/repo1",
		"gh pr ready 202 --repo myorg/repo1",
	} {
		if !strings.Contains(msg.Prompt, want) {
			t.Fatalf("issue 101 is covered only by an unfinished task draft (PR #202), but the assignment prompt does not tell the worker to finish it: prompt lacks %q", want)
		}
	}
}

// A draft that was updated a moment ago may still be somebody's live work.
func TestUnfinishedDraft_FreshTaskDraftIsNotHandedOut(t *testing.T) {
	hub, reads := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-5*time.Minute)))
	msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
	if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
		t.Fatalf("issue 101's task draft was updated 5 minutes ago, so nobody may be handed the issue yet: got %s, want task_unavailable", got)
	}
	if *reads == 0 {
		t.Fatalf("the draft that covers issue 101 was never read")
	}
}

// A relay that cannot push to the draft's branch could only open a second
// pull request, which the gh wrapper refuses: it must not get the issue. The
// refusal is for that relay only.
func TestUnfinishedDraft_RelayThatCannotPushIsNotHandedTheIssue(t *testing.T) {
	hub, _ := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
	first := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-ud-outsider"))
	if got := unfinishedDraftTestType(first); got != "task_unavailable" {
		t.Fatalf("a relay that cannot push to the draft's branch was handed issue 101: got %s, want task_unavailable", got)
	}
	second := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
	if got := unfinishedDraftTestType(second); got != "task_assign" {
		t.Fatalf("refusing one relay must not withhold issue 101 from a relay that can push: got %s, want task_assign", got)
	}
	if !strings.Contains(second.Prompt, "UNFINISHED DRAFT PULL REQUEST") {
		t.Fatalf("the relay that can push was assigned issue 101 without the unfinished-draft section")
	}
}

// An unknown answer is never permission to assign.
func TestUnfinishedDraft_UnreadableDraftIsNotAssigned(t *testing.T) {
	hub, _ := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
	hub.unfinishedDraftHook = func(context.Context, string, int) (unfinishedDraftFacts, error) {
		return unfinishedDraftFacts{}, errors.New("github is unreachable")
	}
	msg := hub.selectTask(unfinishedDraftTestRelay("myorg", "c-ud-owner"))
	if got := unfinishedDraftTestType(msg); got != "task_unavailable" {
		t.Fatalf("the draft that covers issue 101 could not be read, so the issue must not be assigned on an unknown answer: got %s, want task_unavailable", got)
	}
}

// #25907 stays as it is for a person's own draft: the issue is handed out
// as fresh work to any relay, with no unfinished-draft section. This test
// passes before and after the fix.
func TestUnfinishedDraft_PersonsDraftKeepsTheFreshIssueTask(t *testing.T) {
	facts := unfinishedDraftTestFacts(time.Now().Add(-5 * time.Minute))
	facts.Body = "Fixes #101. My own work in progress."
	hub, _ := unfinishedDraftTestHub(t, facts)
	msg := hub.selectTask(unfinishedDraftTestRelay("outsider", "c-ud-outsider"))
	if got := unfinishedDraftTestType(msg); got != "task_assign" {
		t.Fatalf("a person's own draft must not withhold issue 101 (#25907): got %s, want task_assign", got)
	}
	if strings.Contains(msg.Prompt, "UNFINISHED DRAFT PULL REQUEST") {
		t.Fatalf("a person's own draft was handed out as unfinished hive work")
	}
}

func TestUnfinishedDraft_OnlyAHiveTasksOwnDraftQualifies(t *testing.T) {
	base := unfinishedDraftTestFacts(time.Now().Add(-2 * time.Hour))
	with := func(change func(*unfinishedDraftFacts)) unfinishedDraftFacts {
		f := base
		f.Labels = append([]string(nil), base.Labels...)
		change(&f)
		return f
	}
	cases := []struct {
		name  string
		facts unfinishedDraftFacts
		want  bool
	}{
		{"a hive task's own draft", base, true},
		{"a hive task's draft whose body ends with the attribution trailer", with(func(f *unfinishedDraftFacts) {
			f.Body = unfinishedDraftTestBody + "\n\n-- hive: backend=claude model=claude-opus-4 effort=medium"
		}), true},
		{"a person's own draft", with(func(f *unfinishedDraftFacts) { f.Body = "Fixes #101. My own work in progress." }), false},
		{"a pull request that is not a draft", with(func(f *unfinishedDraftFacts) { f.Draft = false }), false},
		{"a pull request that is not open", with(func(f *unfinishedDraftFacts) { f.Open = false }), false},
		{"a draft whose branch is in a fork", with(func(f *unfinishedDraftFacts) { f.HeadRepo = "someone/repo1" }), false},
		{"a draft into another repository", with(func(f *unfinishedDraftFacts) { f.BaseRepo = "myorg/other" }), false},
		{"a draft with no branch name", with(func(f *unfinishedDraftFacts) { f.HeadRef = "" }), false},
		{"a draft-first draft", with(func(f *unfinishedDraftFacts) { f.Body = "<!-- hive:draft-first -->\n" + unfinishedDraftTestBody }), false},
		{"a draft labelled do-not-merge", with(func(f *unfinishedDraftFacts) { f.Labels = append(f.Labels, "do-not-merge") }), false},
		{"a draft labelled do-not-merge/hold", with(func(f *unfinishedDraftFacts) { f.Labels = append(f.Labels, "do-not-merge/hold") }), false},
		{"a draft labelled hold", with(func(f *unfinishedDraftFacts) { f.Labels = append(f.Labels, "hold") }), false},
	}
	for _, tc := range cases {
		if got := isUnfinishedTaskDraft("myorg/repo1", tc.facts); got != tc.want {
			t.Fatalf("isUnfinishedTaskDraft(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestUnfinishedDraft_FactsFromPR(t *testing.T) {
	updated := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	pr := &gh.PullRequest{
		State:     gh.Ptr("open"),
		Draft:     gh.Ptr(true),
		Body:      gh.Ptr(unfinishedDraftTestBody),
		HTMLURL:   gh.Ptr("https://github.com/myorg/repo1/pull/202"),
		UpdatedAt: &gh.Timestamp{Time: updated},
		Head:      &gh.PullRequestBranch{Ref: gh.Ptr("fix-101-test-first"), Repo: &gh.Repository{FullName: gh.Ptr("myorg/repo1")}},
		Base:      &gh.PullRequestBranch{Ref: gh.Ptr("v6"), Repo: &gh.Repository{FullName: gh.Ptr("myorg/repo1")}},
		Labels:    []*gh.Label{{Name: gh.Ptr("do-not-merge/work-in-progress")}},
	}
	got := unfinishedDraftFactsFromPR(pr)
	if !got.Open || !got.Draft || got.HeadRepo != "myorg/repo1" || got.BaseRepo != "myorg/repo1" ||
		got.HeadRef != "fix-101-test-first" || got.Body != unfinishedDraftTestBody ||
		got.URL != "https://github.com/myorg/repo1/pull/202" || !got.UpdatedAt.Equal(updated) ||
		len(got.Labels) != 1 || got.Labels[0] != "do-not-merge/work-in-progress" {
		t.Fatalf("unfinishedDraftFactsFromPR lost a field the draft check needs")
	}
	pr.Merged = gh.Ptr(true)
	if unfinishedDraftFactsFromPR(pr).Open {
		t.Fatalf("a merged pull request must not read as open")
	}
	if unfinishedDraftFactsFromPR(nil).Open {
		t.Fatalf("a nil pull request must not read as open")
	}
}

// The claim names the draft's repository. A draft in another repository
// says nothing about this one: the issue keeps the fresh-work behaviour and
// the draft is not read. A claim that names no repository is read.
func TestUnfinishedDraft_ClaimInAnotherRepositoryIsNotRead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		prRepo    string
		wantReads int
		want      unfinishedDraftVerdict
	}{
		{"another repository", "myorg/other", 0, unfinishedDraftNone},
		{"no repository", "", 1, unfinishedDraftAdopt},
		{"this repository", "myorg/repo1", 1, unfinishedDraftAdopt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, reads := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
			claimed := hub.server.deps.IssueClaimed
			hub.server.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
				c, ok := claimed(repo, number)
				c.PRRepo = tc.prRepo
				return c, ok
			}
			draft, verdict, err := hub.unfinishedDraftFor(context.Background(), "myorg/repo1", 101, "", "myorg", time.Now())
			if err != nil {
				t.Fatalf("unfinishedDraftFor: %v", err)
			}
			if verdict != tc.want || *reads != tc.wantReads {
				t.Fatalf("claim PRRepo=%q: verdict %v after %d draft reads, want %v after %d", tc.prRepo, verdict, *reads, tc.want, tc.wantReads)
			}
			if (draft == nil) != (tc.want == unfinishedDraftNone) {
				t.Fatalf("claim PRRepo=%q: draft %+v for verdict %v", tc.prRepo, draft, verdict)
			}
		})
	}
}

// A failed read is an error, never a verdict; a successful read is never an
// error.
func TestUnfinishedDraft_ReadErrorIsReturned(t *testing.T) {
	hub, _ := unfinishedDraftTestHub(t, unfinishedDraftTestFacts(time.Now().Add(-2*time.Hour)))
	if _, verdict, err := hub.unfinishedDraftFor(context.Background(), "myorg/repo1", 101, "", "myorg", time.Now()); err != nil || verdict != unfinishedDraftAdopt {
		t.Fatalf("a readable quiet task draft: verdict %v, err %v; want adopt and no error", verdict, err)
	}
	readErr := errors.New("github is unreachable")
	hub.unfinishedDraftHook = func(context.Context, string, int) (unfinishedDraftFacts, error) {
		return unfinishedDraftFacts{}, readErr
	}
	draft, verdict, err := hub.unfinishedDraftFor(context.Background(), "myorg/repo1", 101, "", "myorg", time.Now())
	if !errors.Is(err, readErr) || draft != nil || verdict != unfinishedDraftNone {
		t.Fatalf("an unreadable draft: draft %+v, verdict %v, err %v; want nil, none and the read error", draft, verdict, err)
	}
}
