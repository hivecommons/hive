package pushbroker

import (
	"context"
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
