package pushbroker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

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
		testSignoff+humanTrailerForTest+"\n"+claudeTrailerForTest+"\n")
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

func TestBrokerRefusesOlderCommitWithAIAttribution(t *testing.T) {
	t.Setenv(prosefilter.AIAttributionEnv, "")
	dir := initRepo(t)
	writeCommit(t, dir, "base.txt", "base\n")
	runGit(t, dir, "branch", "base")
	commitWithMessage(t, dir, "fix: first\n\n"+testSignoff+claudeTrailerForTest+"\n")
	writeCommit(t, dir, "b.txt", "b\n")
	r := &recordingRunner{}
	res, err := (&Broker{Workspace: dir, Branch: "work", Repo: "hivecommons/hive", BaseRef: "base", Minter: fakeMinter{"ghs_pushbroker"}, Runner: r}).Run(context.Background())
	if err == nil || res.Pushed || r.argsOnPush != nil {
		t.Fatalf("Run = %+v, %v; want the push refused", res, err)
	}
	for _, want := range []string{"AI tool attribution", "Co-Authored-By: Claude Opus 5.5", "keep the Signed-off-by"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q must mention %q", err, want)
		}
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

// rejectAIAttribution's own decisions over scripted git output: a person's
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
		{"lane commit refused", &scriptedGit{replies: map[string]string{
			logKey: record("bbb222", "Hive Test", "hive@example.com", claudeMsg),
		}}, "AI tool attribution"},
		{"log read fails", &scriptedGit{fails: map[string]error{logKey: errors.New("bad revision")}}, "reading outgoing commits for the AI attribution guard"},
		{"identity lookup fails", &scriptedGit{fails: map[string]error{"var GIT_AUTHOR_IDENT": errors.New("no ident")}}, "no ident"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: tc.git}).rejectAIAttribution(context.Background(), "base", true)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("rejectAIAttribution = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("rejectAIAttribution = %v, want it to mention %q", err, tc.wantErr)
			}
		})
	}
	t.Run("switch off reads nothing", func(t *testing.T) {
		t.Setenv(prosefilter.AIAttributionEnv, "off")
		git := &scriptedGit{}
		if err := (&Broker{Workspace: fakeGitWorkspace(t), Runner: git}).rejectAIAttribution(context.Background(), "base", true); err != nil || len(git.calls) != 0 {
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
