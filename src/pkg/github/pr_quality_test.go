package github

import (
	"testing"
	"time"
)

func TestFirstPushCIVerdictPassFailUnknown(t *testing.T) {
	cases := []struct {
		name string
		in   CommitChecksSummary
		want string // "pass", "fail", "unknown"
	}{
		{"all green", CommitChecksSummary{Total: 3, Green: 3}, "pass"},
		{"one failed", CommitChecksSummary{Total: 3, Green: 2, Red: []string{"test"}, Failed: []string{"test"}}, "fail"},
		{"failure while others pending is unknown", CommitChecksSummary{Total: 3, Green: 1, Pending: 1, Red: []string{"lint"}, Failed: []string{"lint"}}, "unknown"},
		{"no checks", CommitChecksSummary{}, "unknown"},
		{"pending", CommitChecksSummary{Total: 2, Green: 1, Pending: 1}, "unknown"},
		{"cancelled only", CommitChecksSummary{Total: 2, Green: 1, Red: []string{"build"}}, "unknown"},
	}
	for _, tc := range cases {
		got := "unknown"
		if v := firstPushCIVerdict(tc.in); v != nil {
			got = map[bool]string{true: "pass", false: "fail"}[*v]
		}
		if got != tc.want {
			t.Errorf("%s: verdict = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestPRFirstPushHead(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	commits := []PRCommit{
		{SHA: "a", AuthoredAt: created.Add(-2 * time.Hour)},
		{SHA: "b", AuthoredAt: created.Add(-time.Minute)},
		{SHA: "c", AuthoredAt: created.Add(time.Hour)},
	}
	if got := prFirstPushHead(PullRequest{CreatedAt: created}, commits); got != "b" {
		t.Fatalf("first head = %q, want b (last commit before the PR opened)", got)
	}
	late := []PRCommit{{SHA: "x", AuthoredAt: created.Add(time.Hour)}, {SHA: "y", AuthoredAt: created.Add(2 * time.Hour)}}
	if got := prFirstPushHead(PullRequest{CreatedAt: created}, late); got != "x" {
		t.Fatalf("first head = %q, want the oldest commit x", got)
	}
	if got := prFirstPushHead(PullRequest{}, commits); got != "" {
		t.Fatalf("first head without a creation time = %q, want unknown", got)
	}
	if got := prFirstPushHead(PullRequest{CreatedAt: created}, nil); got != "" {
		t.Fatalf("first head without commits = %q, want unknown", got)
	}
}

func TestPRMaintainerCommitsHumanVsBot(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	merged := created.Add(5 * time.Hour)
	pr := PullRequest{Author: "agent-user", CreatedAt: created, MergedAt: merged}
	commits := []PRCommit{
		{SHA: "1", Author: "agent-user", AuthoredAt: created, ParentCount: 1},
		{SHA: "2", Author: "pre-commit-ci[bot]", AuthoredAt: created.Add(time.Hour), ParentCount: 1},
		{SHA: "3", Author: "maintainer", AuthoredAt: created.Add(2 * time.Hour), ParentCount: 1},
		{SHA: "4", Author: "maintainer", AuthoredAt: created.Add(3 * time.Hour), ParentCount: 2},
		{SHA: "5", Author: "hive-fixer", Message: "fix\n\n-- hive: agent=scanner backend=claude model=claude-opus-5", AuthoredAt: created.Add(4 * time.Hour), ParentCount: 1},
		{SHA: "6", Author: "", AuthoredAt: created.Add(4 * time.Hour), ParentCount: 1},
	}
	n, known := prMaintainerCommits(pr, commits)
	if !known || n != 1 {
		t.Fatalf("maintainer commits = %d (known %v), want 1 human commit, bot/merge/agent/unknown commits ignored", n, known)
	}

	botOnly := commits[:2]
	if n, known := prMaintainerCommits(pr, botOnly); !known || n != 0 {
		t.Fatalf("bot-only commits = %d (known %v), want 0 known", n, known)
	}

	if _, known := prMaintainerCommits(PullRequest{CreatedAt: created}, commits); known {
		t.Fatal("unknown PR author must leave authorship unknown, not count as 0")
	}

	afterMerge := []PRCommit{{SHA: "z", Author: "maintainer", AuthoredAt: merged.Add(time.Hour), ParentCount: 1}}
	if n, _ := prMaintainerCommits(pr, afterMerge); n != 0 {
		t.Fatalf("commit after merge counted: %d", n)
	}
}

func TestBuildPRReworkStatsStampsMaintainerCommits(t *testing.T) {
	isolateReworkState(t)
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	pr := PullRequest{Author: "agent-user", CreatedAt: created, MergedAt: created.Add(time.Hour)}
	got := BuildPRReworkStats(pr, nil, []PRCommit{
		{SHA: "1", Author: "agent-user", AuthoredAt: created, ParentCount: 1},
		{SHA: "2", Author: "maintainer", AuthoredAt: created.Add(30 * time.Minute), ParentCount: 1},
	})
	if !got.MaintainerCommitsKnown || got.MaintainerCommits != 1 {
		t.Fatalf("stats = %+v, want one known maintainer commit", got)
	}
	if got.FirstPushCIPassed != nil {
		t.Fatal("BuildPRReworkStats must not invent a first-push CI verdict")
	}
}

func TestBuildPRReworkStatsHiveFixerExcludesFirstPass(t *testing.T) {
	isolateReworkState(t)
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	merged := created.Add(2 * time.Hour)
	pr := PullRequest{
		Repo: "hivecommons/hive", Number: 101,
		Author: "alice", CreatedAt: created, MergedAt: merged,
	}
	commits := []PRCommit{
		{SHA: "c1", Author: "alice", Message: "initial fix", AuthoredAt: created.Add(-5 * time.Minute), ParentCount: 1},
		{SHA: "c2", Author: "hive-fixer", Message: "fix review findings\n\n-- hive: agent=scanner backend=claude model=claude-sonnet-5-5", AuthoredAt: created.Add(time.Hour), ParentCount: 1},
	}
	got := BuildPRReworkStats(pr, nil, commits)
	if got.FirstPass {
		t.Fatal("PR with hive fixer commits must not count as a first-pass merge")
	}
	if !got.HiveFixerCommitsKnown || got.HiveFixerCommits != 1 {
		t.Fatalf("HiveFixerCommits = %d (known=%v), want 1 known", got.HiveFixerCommits, got.HiveFixerCommitsKnown)
	}
	if len(got.FixCommitAuthors) != 1 || got.FixCommitAuthors[0] != FixCommitAuthorHiveFixer {
		t.Fatalf("FixCommitAuthors = %v, want [hive_fixer]", got.FixCommitAuthors)
	}
	if got.MaintainerCommits != 0 {
		t.Fatalf("MaintainerCommits = %d, want 0 for attributed hive fixer commit", got.MaintainerCommits)
	}
}

func TestBuildPRReworkStatsClassifiesFixCommitAuthors(t *testing.T) {
	isolateReworkState(t)
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	firstReview := created.Add(30 * time.Minute)
	merged := created.Add(4 * time.Hour)
	pr := PullRequest{
		Repo: "hivecommons/hive", Number: 102,
		Author: "alice", CreatedAt: created, MergedAt: merged,
	}
	reviews := []prReviewEvent{
		{State: "CHANGES_REQUESTED", Author: "hive[bot]", AuthorType: "Bot", CommitID: "c1", SubmittedAt: firstReview},
	}
	commits := []PRCommit{
		{SHA: "c1", Author: "alice", Message: "init", AuthoredAt: created, ParentCount: 1},
		{SHA: "c2", Author: "alice", Message: "address comment", AuthoredAt: firstReview.Add(15 * time.Minute), ParentCount: 1},
		{SHA: "c3", Author: "hive-fixer", Message: "Hive-Fix-Attempt: 1/3\n\n-- hive: agent=scanner backend=claude model=claude-opus-5", AuthoredAt: firstReview.Add(30 * time.Minute), ParentCount: 1},
		{SHA: "c4", Author: "maintainer", Message: "tweak nit", AuthoredAt: firstReview.Add(45 * time.Minute), ParentCount: 1},
	}
	got := BuildPRReworkStats(pr, reviews, commits)
	want := []string{FixCommitAuthorContributor, FixCommitAuthorHiveFixer, FixCommitAuthorMaintainer}
	if len(got.FixCommitAuthors) != len(want) {
		t.Fatalf("FixCommitAuthors = %v, want %v", got.FixCommitAuthors, want)
	}
	for i := range want {
		if got.FixCommitAuthors[i] != want[i] {
			t.Fatalf("FixCommitAuthors = %v, want %v", got.FixCommitAuthors, want)
		}
	}
}

func TestBuildPRReworkStatsContributorTrailerFollowUpNotHiveFixer(t *testing.T) {
	isolateReworkState(t)
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	firstReview := created.Add(30 * time.Minute)
	merged := created.Add(2 * time.Hour)
	reviews := []prReviewEvent{
		{State: "CHANGES_REQUESTED", Author: "hive[bot]", AuthorType: "Bot", CommitID: "c1", SubmittedAt: firstReview},
	}

	for _, prAgent := range []string{"", "contributor"} {
		pr := PullRequest{
			Repo: "hivecommons/hive", Number: 103,
			Author: "alice", HiveAgent: prAgent, CreatedAt: created, MergedAt: merged,
		}
		commits := []PRCommit{
			{SHA: "c1", Author: "alice", Message: "init\n\n-- hive: agent=contributor backend=claude model=claude-sonnet-5-5", AuthoredAt: created, ParentCount: 1},
			{SHA: "c2", Author: "alice", Message: "address review\n\n-- hive: agent=contributor backend=claude model=claude-sonnet-5-5", AuthoredAt: firstReview.Add(15 * time.Minute), ParentCount: 1},
		}
		got := BuildPRReworkStats(pr, reviews, commits)
		if got.HiveFixerCommits != 0 {
			t.Fatalf("pr.HiveAgent=%q: HiveFixerCommits = %d, want 0 for contributor's own follow-up commit", prAgent, got.HiveFixerCommits)
		}
		if len(got.FixCommitAuthors) != 1 || got.FixCommitAuthors[0] != FixCommitAuthorContributor {
			t.Fatalf("pr.HiveAgent=%q: FixCommitAuthors = %v, want [contributor]", prAgent, got.FixCommitAuthors)
		}
	}

	// A post-review commit carrying agent=fixer is still classed as a hive fixer
	// even when pr.HiveAgent is empty or contributor.
	prFixer := PullRequest{
		Repo: "hivecommons/hive", Number: 104,
		Author: "alice", HiveAgent: "", CreatedAt: created, MergedAt: merged,
	}
	fixerCommits := []PRCommit{
		{SHA: "c1", Author: "alice", Message: "init", AuthoredAt: created, ParentCount: 1},
		{SHA: "c2", Author: "alice", Message: "fix\n\n-- hive: agent=fixer backend=claude model=claude-opus-5", AuthoredAt: firstReview.Add(15 * time.Minute), ParentCount: 1},
	}
	gotFixer := BuildPRReworkStats(prFixer, reviews, fixerCommits)
	if gotFixer.HiveFixerCommits != 1 {
		t.Fatalf("HiveFixerCommits = %d, want 1 for agent=fixer follow-up", gotFixer.HiveFixerCommits)
	}
	if len(gotFixer.FixCommitAuthors) != 1 || gotFixer.FixCommitAuthors[0] != FixCommitAuthorHiveFixer {
		t.Fatalf("FixCommitAuthors = %v, want [hive_fixer]", gotFixer.FixCommitAuthors)
	}
}
