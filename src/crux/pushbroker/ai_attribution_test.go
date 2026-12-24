package pushbroker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/prosefilter"
)

// AI tool attribution in commits the broker pushes (hivecommons/hive#20620).

const (
	claudeTrailerForTest = "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
	humanTrailerForTest  = "Co-authored-by: dana <4+dana@users.noreply.github.com>"
)

func TestBrokerStripsAIAttributionFromHeadCommit(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	dir := initRepo(t)
	commitWithMessage(t, dir, "fix: a\n\nWhy.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n\n"+
		testSignoff+humanTrailerForTest+"\nSigned-off-by: Claude Code <noreply@anthropic.com>\n"+claudeTrailerForTest+"\n")
	before := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD"))
	r := &recordingRunner{}
	res, err := (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", Minter: fakeMinter{"ghs_pushbroker"}, Runner: r}).Run(context.Background())
	if err != nil || !res.Pushed {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	want := "fix: a\n\nWhy.\n\n" + testSignoff + humanTrailerForTest + "\n"
	if got := headMessage(t, dir); got != want {
		t.Fatalf("HEAD message = %q, want %q", got, want)
	}
	if after := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD")); after == before || res.Commit != after {
		t.Fatalf("Result.Commit = %s, HEAD %s (was %s): the amend must be what is pushed", res.Commit, after, before)
	}
}

func TestBrokerRewritesOlderCommitsWithAIAttribution(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	dir := initRepo(t)
	writeCommit(t, dir, "base.txt", "base\n")
	runGit(t, dir, "branch", "base")
	baseSHA := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "base"))
	commitWithMessage(t, dir, "fix: first\n\n"+testSignoff+humanTrailerForTest+"\n"+claudeTrailerForTest+"\n")
	writeCommit(t, dir, "b.txt", "b\n")
	runGit(t, dir, "commit", "--amend", "--cleanup=verbatim", "-m", "test: second\n\n"+testSignoff+"Co-authored-by: Copilot <175728472+Copilot@users.noreply.github.com>\n")
	treeBefore := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD^{tree}"))
	r := &recordingRunner{}
	var buf strings.Builder
	res, err := (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", BaseRef: "base", Minter: fakeMinter{"ghs_pushbroker"}, Runner: r,
		Logger: slog.New(slog.NewTextHandler(&buf, nil))}).Run(context.Background())
	if err != nil || !res.Pushed {
		t.Fatalf("Run = %+v, %v; want both commits cleaned and pushed", res, err)
	}
	if !strings.Contains(buf.String(), "removed AI tool attribution from older outgoing commits") {
		t.Fatalf("the replay was not logged: %s", buf.String())
	}
	head := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD"))
	if res.Commit != head {
		t.Fatalf("Result.Commit = %s, HEAD %s: the rewritten tip must be what is pushed", res.Commit, head)
	}
	if got := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD^{tree}")); got != treeBefore {
		t.Fatalf("the replay changed the tree: %s -> %s", treeBefore, got)
	}
	if got := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD~2")); got != baseSHA {
		t.Fatalf("the replay must sit on the base %s, got %s", baseSHA, got)
	}
	log := runGitOutput(t, dir, "log", "--format=%B%x00%an <%ae>", "base..HEAD")
	for _, banned := range []string{"Claude", "Copilot"} {
		if strings.Contains(log, banned) {
			t.Fatalf("outgoing commits still credit %s:\n%s", banned, log)
		}
	}
	if strings.Count(log, strings.TrimSpace(testSignoff)) != 2 || !strings.Contains(log, humanTrailerForTest) {
		t.Fatalf("the replay lost a sign-off or the human co-author:\n%s", log)
	}
	if authors := runGitOutput(t, dir, "log", "--format=%an <%ae>|%cn <%ce>", "base..HEAD"); strings.Count(authors, "Hive Test <hive@example.com>|Hive Test <hive@example.com>") != 2 {
		t.Fatalf("the replay changed an author or committer:\n%s", authors)
	}
}

// When the replay is not possible (here a merge in the outgoing range), the
// push is refused with the line to remove rather than sent with it.
func TestBrokerRefusesWhenReplayIsNotPossible(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	dir := initRepo(t)
	writeCommit(t, dir, "base.txt", "base\n")
	runGit(t, dir, "branch", "base")
	commitWithMessage(t, dir, "fix: first\n\n"+testSignoff+claudeTrailerForTest+"\n")
	runGit(t, dir, "checkout", "-q", "-b", "side", "base")
	writeCommit(t, dir, "side.txt", "side\n")
	runGit(t, dir, "checkout", "-q", "work")
	runGit(t, dir, "merge", "-q", "--no-ff", "-m", "Merge side", "side")
	r := &recordingRunner{}
	res, err := (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", BaseRef: "base", Minter: fakeMinter{"ghs_pushbroker"}, Runner: r}).Run(context.Background())
	if err == nil || res.Pushed || r.argsOnPush != nil {
		t.Fatalf("Run = %+v, %v; want the push refused", res, err)
	}
	for _, want := range []string{"AI tool attribution", "Co-Authored-By: Claude Opus 5.5", "could not rewrite it", "keep the lane's own Signed-off-by"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q must mention %q", err, want)
		}
	}
}

// A HEAD someone else authored is theirs to word: the amend leaves it alone.
func TestBrokerLeavesAPersonsHeadAttributionAlone(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	dir := initRepo(t)
	writeCommit(t, dir, "base.txt", "base\n")
	msg := "fix: theirs\n\nSigned-off-by: Andy <andy@example.com>\n" + claudeTrailerForTest + "\n"
	runGit(t, dir, "commit", "--allow-empty", "--cleanup=verbatim", "--author", "Andy <andy@example.com>", "-m", msg)
	if (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", Runner: &recordingRunner{}}).sanitizeHeadCommitMessage(context.Background()) {
		t.Fatal("a person's HEAD must not be amended")
	}
	if got := headMessage(t, dir); got != msg {
		t.Fatalf("a person's HEAD message changed: %q", got)
	}
}

func TestBrokerKeepsHumanCoauthorAndSwitchOff(t *testing.T) {
	t.Run("human co-author only", func(t *testing.T) {
		t.Setenv(prosefilter.AIAttributionEnv, "")
		dir := initRepo(t)
		msg := commitWithMessage(t, dir, "fix: a\n\n"+testSignoff+humanTrailerForTest+"\n")
		res, err := (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", Minter: fakeMinter{"ghs_pushbroker"}, Runner: &recordingRunner{}}).Run(context.Background())
		if err != nil || !res.Pushed {
			t.Fatalf("Run = %+v, %v", res, err)
		}
		if got := headMessage(t, dir); got != msg {
			t.Fatalf("a human co-author must be left alone: %q", got)
		}
	})
	t.Run("switch off", func(t *testing.T) {
		t.Setenv(prosefilter.AIAttributionEnv, "false")
		dir := initRepo(t)
		msg := commitWithMessage(t, dir, "fix: a\n\n"+testSignoff+claudeTrailerForTest+"\n")
		res, err := (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", Minter: fakeMinter{"ghs_pushbroker"}, Runner: &recordingRunner{}}).Run(context.Background())
		if err != nil || !res.Pushed {
			t.Fatalf("Run = %+v, %v", res, err)
		}
		if got := headMessage(t, dir); got != msg {
			t.Fatalf("switch off still rewrote the message: %q", got)
		}
	})
}

// cleanOutgoingAttribution's own decisions over scripted git output: a person's
// commit and a malformed record are skipped, a lane commit is refused, and
// a failed read or identity lookup surfaces instead of passing silently.
func TestRejectAIAttributionDecisions(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	logKey := strings.Join(outgoingCommitLogArgs("base", true), " ")
	record := func(sha, name, email, msg string) string {
		return sha + "\x00" + name + "\x00" + email + "\x00" + name + "\x00" + email + "\x00" + msg + "\x1e"
	}
	claudeMsg := "fix\n\n" + testSignoff + claudeTrailerForTest + "\n"
	cases := []struct {
		name    string
		git     *scriptedGit
		wantErr string
	}{
		{"person commit and malformed record pass", &scriptedGit{replies: map[string]string{
			logKey: record("aaa111", "Andy", "andy@example.com", claudeMsg) + "garbage\x1e",
		}}, ""},
		{"lane commit refused when the replay fails", &scriptedGit{replies: map[string]string{
			logKey: record("bbb222", "Hive Test", "hive@example.com", claudeMsg),
		}}, "AI tool attribution"},
		{"log read fails", &scriptedGit{fails: map[string]error{logKey: errors.New("bad revision")}}, "reading outgoing commits for the AI attribution guard"},
		{"identity lookup fails", &scriptedGit{fails: map[string]error{"var GIT_AUTHOR_IDENT": errors.New("no ident")}}, "no ident"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: tc.git}).cleanOutgoingAttribution(context.Background(), "base", true)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("cleanOutgoingAttribution = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("cleanOutgoingAttribution = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
	t.Run("switch off reads nothing", func(t *testing.T) {
		t.Setenv(prosefilter.AIAttributionEnv, "off")
		git := &scriptedGit{}
		if _, err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: git}).cleanOutgoingAttribution(context.Background(), "base", true); err != nil || len(git.calls) != 0 {
			t.Fatalf("err=%v calls=%v, want no work with the switch off", err, git.calls)
		}
	})
}

// The App-linked identity joins the lane's emails, so a commit made as the
// App bot is judged as the lane's own.
func TestSignoffLaneAddsAppIdentity(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "")
	b := &Broker{Workspace: fakeGitWorkspace(t), AgentName: "scanner", AppBotUserID: 280983584, AppBotLogin: "hivecommons-hive[bot]", Runner: &scriptedGit{}}
	lane, ok, err := b.signoffLane(context.Background())
	if err != nil || !ok || len(lane.Emails) != 2 {
		t.Fatalf("signoffLane = %+v, %v, %v; want the git and App emails", lane, ok, err)
	}
	if _, ok, err := (&Broker{Workspace: fakeGitWorkspace(t), AgentName: "Not A Lane!", Runner: &scriptedGit{}}).signoffLane(context.Background()); ok || err != nil {
		t.Fatalf("an agent with no identity must report ok=false, got ok=%v err=%v", ok, err)
	}
}

// The HEAD amend logs how many attribution lines it removed, and does
// nothing at all with both switches off.
func TestBrokerLogsAttributionRemovalAndBothSwitchesOff(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	dir := initRepo(t)
	commitWithMessage(t, dir, "fix: a\n\n"+testSignoff+claudeTrailerForTest+"\n")
	var buf strings.Builder
	b := &Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", Runner: &recordingRunner{}, Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	if !b.sanitizeHeadCommitMessage(context.Background()) {
		t.Fatal("HEAD with a Claude trailer must be amended")
	}
	if log := buf.String(); !strings.Contains(log, "removed AI tool attribution") || !strings.Contains(log, "lines=1") {
		t.Fatalf("removal not logged with its count: %s", log)
	}

	t.Setenv(prosefilter.AIAttributionEnv, "false")
	t.Setenv(prosefilter.AgentWritesEnv, "false")
	dir = initRepo(t)
	msg := commitWithMessage(t, dir, "fix: a\n\n"+testSignoff+claudeTrailerForTest+"\n")
	if (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", Runner: &recordingRunner{}}).sanitizeHeadCommitMessage(context.Background()) {
		t.Fatal("both switches off must not amend")
	}
	if got := headMessage(t, dir); got != msg {
		t.Fatalf("message changed with both switches off: %q", got)
	}
}

var testLane = gitidentity.SignoffLane{Name: "Hive Test", Emails: []string{"hive@example.com"}}

// replayRepo is a branch "work" on top of "base" whose older lane commit
// carries a Claude trailer and whose HEAD is clean.
func replayRepo(t *testing.T) string {
	t.Helper()
	dir := initRepo(t)
	writeCommit(t, dir, "base.txt", "base\n")
	runGit(t, dir, "branch", "base")
	commitWithMessage(t, dir, "fix: first\n\n"+testSignoff+claudeTrailerForTest+"\n")
	writeCommit(t, dir, "b.txt", "b\n")
	return dir
}

func TestReplayWithoutAttributionFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("no base", func(t *testing.T) {
		if err := (&Broker{Workspace: replayRepo(t), Runner: &recordingRunner{}}).replayWithoutAttribution(ctx, "", false, testLane); err == nil {
			t.Fatal("a replay without a base must fail")
		}
	})
	for _, substr := range []string{"rev-parse --verify base^{commit}", "rev-parse HEAD", "rev-list --reverse --parents", "cat-file commit", "commit-tree", "update-ref"} {
		t.Run(substr, func(t *testing.T) {
			dir := replayRepo(t)
			head := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD"))
			r := &failingRunner{failSubstr: substr, failErr: errors.New("injected")}
			if err := (&Broker{Workspace: dir, Runner: r}).replayWithoutAttribution(ctx, "base", true, testLane); err == nil {
				t.Fatalf("a %s failure must fail the replay", substr)
			}
			if got := strings.TrimSpace(runGitOutput(t, dir, "rev-parse", "HEAD")); got != head {
				t.Fatalf("a failed replay moved HEAD: %s -> %s", head, got)
			}
		})
	}
	t.Run("a person's commit would have to move", func(t *testing.T) {
		dir := replayRepo(t)
		runGit(t, dir, "commit", "--allow-empty", "--author", "Andy <andy@example.com>", "-m", "theirs")
		err := (&Broker{Workspace: dir, Runner: &recordingRunner{}}).replayWithoutAttribution(ctx, "base", true, testLane)
		if err == nil || !strings.Contains(err.Error(), "would have to move") {
			t.Fatalf("replay = %v, want a refusal to move a person's commit", err)
		}
	})
	t.Run("nothing to rewrite", func(t *testing.T) {
		dir := initRepo(t)
		writeCommit(t, dir, "base.txt", "base\n")
		runGit(t, dir, "branch", "base")
		writeCommit(t, dir, "b.txt", "b\n")
		if err := (&Broker{Workspace: dir, Runner: &recordingRunner{}}).replayWithoutAttribution(ctx, "base", true, testLane); err == nil || !strings.Contains(err.Error(), "nothing to rewrite") {
			t.Fatalf("replay = %v, want nothing to rewrite", err)
		}
	})
	scripted := func(listing, object string) *scriptedGit {
		return &scriptedGit{replies: map[string]string{
			"rev-parse --verify base^{commit}":        "b0\n",
			"rev-parse HEAD":                          "h1\n",
			"rev-list --reverse --parents base..HEAD": listing,
			"cat-file commit c1":                      object,
		}}
	}
	for name, git := range map[string]*scriptedGit{
		"root commit":       scripted("c1\n", ""),
		"unreadable header": scripted("c1 b0\n", "tree t1\n\nmsg\n"),
		// A blank listing line is skipped; c1 is clean and stays, and the
		// unscripted read of c2 then fails.
		"blank line then unreadable commit": scripted("c1 b0\n \nc2 c1",
			"tree t1\nauthor Hive Test <hive@example.com> 1700000000 +0000\ncommitter Hive Test <hive@example.com> 1700000000 +0000\n\nmsg\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: git}).replayWithoutAttribution(ctx, "base", true, testLane); err == nil {
				t.Fatalf("%s must fail the replay", name)
			}
		})
	}
}

func TestRejudgeReplayedHead(t *testing.T) {
	ctx := context.Background()
	if err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: &scriptedGit{fails: map[string]error{"rev-parse HEAD": errors.New("gone")}}}).rejudgeReplayedHead(ctx, &Result{}, "base", true); err == nil {
		t.Fatal("an unreadable HEAD must fail")
	}
	logKey := strings.Join(outgoingCommitLogArgs("base", true), " ")
	unsigned := &scriptedGit{replies: map[string]string{
		"rev-parse HEAD": "h1\n",
		logKey:           "h1\x00Hive Test\x00hive@example.com\x00Hive Test\x00hive@example.com\x00fix\n\x1e",
	}}
	if err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: unsigned}).rejudgeReplayedHead(ctx, &Result{}, "base", true); err == nil || !strings.Contains(err.Error(), "Signed-off-by") {
		t.Fatalf("rejudge = %v, want the sign-off guard to run again", err)
	}
	res := &Result{}
	clean := &scriptedGit{replies: map[string]string{
		"rev-parse HEAD": "h1\n",
		"diff-tree --root --no-commit-id --no-renames --name-only -r -z HEAD": "pkg/safe.go\x00",
	}}
	// The changed-files guard runs on the new HEAD; its own verdict over this
	// scripted workspace does not matter here, only that HEAD was recorded.
	_ = (&Broker{Workspace: fakeGitWorkspace(t), Runner: clean}).rejudgeReplayedHead(ctx, res, "", false)
	if res.Commit != "h1" {
		t.Fatalf("Result.Commit = %q, want the replayed HEAD h1", res.Commit)
	}
}

func TestHeadIsLanes(t *testing.T) {
	ctx := context.Background()
	b := &Broker{Workspace: fakeGitWorkspace(t), Runner: &scriptedGit{}}
	lanes := "tree t\nauthor Hive Test <hive@example.com> 1700000000 +0000\n\nmsg\n"
	if !b.headIsLanes(ctx, lanes) {
		t.Fatal("the lane's own commit must read as the lane's")
	}
	if b.headIsLanes(ctx, "tree t\nauthor Andy <andy@example.com> 1700000000 +0000\n\nmsg\n") {
		t.Fatal("a person's commit must not read as the lane's")
	}
	if b.headIsLanes(ctx, "tree t\n\nmsg\n") {
		t.Fatal("a commit with no author line must not read as the lane's")
	}
	noLane := &Broker{Workspace: fakeGitWorkspace(t), AgentName: "Not A Lane!", Runner: &scriptedGit{}}
	if noLane.headIsLanes(ctx, lanes) {
		t.Fatal("an unresolvable lane must not claim any commit")
	}
}
