package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

// The post-kick push after a broker push during the run (#17933): it is
// leased on what the broker published, never forced over it, and refused
// when the broker rewrote commits the actor then built on.

const (
	brokerPushedSHA    = "4444444444444444444444444444444444444444"
	brokerRewrittenSHA = "5555555555555555555555555555555555555555"
)

// pushRecordingRunner records each git push on top of the kick's fake git.
type pushRecordingRunner struct {
	*brokerRunner
	mu     sync.Mutex
	pushes []string
}

func (r *pushRecordingRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	joined := strings.Join(stripGitConfigArgs(args), " ")
	if strings.Contains(joined, "push ") {
		r.mu.Lock()
		r.pushes = append(r.pushes, joined)
		r.mu.Unlock()
	}
	return r.brokerRunner.Run(ctx, dir, env, name, args...)
}

func newBranchKickSpec(t *testing.T) SandboxKickSpec {
	return SandboxKickSpec{
		Agent: "coder", AgentConfig: configSnapshot{Backend: "claude"}, Message: "fix",
		Org: "o", Repo: "r", WorkspaceDir: t.TempDir(), Image: "agent-image",
	}
}

// The actor kept committing after the broker published the branch: the
// post-kick push builds on the broker's commit with a lease on it.
func TestPostKickPushIsLeasedOnTheBrokerPush(t *testing.T) {
	runner := &pushRecordingRunner{brokerRunner: &brokerRunner{}}
	runner.commits = 1
	exec := &SandboxExecutor{Runner: runner, Launcher: sandboxFakeLauncher{}, PushEnabled: true, Minter: sandboxFakeMinter{}, PRClient: &sandboxFakePR{}}
	state := &substrateBrokerState{tip: brokerPushedSHA, pushed: brokerPushedSHA}
	res, err := exec.runKick(context.Background(), newBranchKickSpec(t), state)
	if err != nil {
		t.Fatalf("runKick: %v", err)
	}
	if len(runner.pushes) != 1 {
		t.Fatalf("pushes = %v", runner.pushes)
	}
	if want := ":" + brokerPushedSHA; !strings.Contains(runner.pushes[0], "--force-with-lease=refs/heads/"+res.Branch+want) {
		t.Errorf("post-kick push %q is not leased on the broker's commit", runner.pushes[0])
	}
}

// The broker rewrote what it published and the actor built on the
// originals: nothing more is pushed, and the reason says why.
func TestPostKickPushRefusedAfterRewrittenBrokerPush(t *testing.T) {
	runner := &pushRecordingRunner{brokerRunner: &brokerRunner{}}
	runner.commits = 1
	exec := &SandboxExecutor{Runner: runner, Launcher: sandboxFakeLauncher{}, PushEnabled: true, Minter: sandboxFakeMinter{}, PRClient: &sandboxFakePR{}}
	state := &substrateBrokerState{tip: brokerPushedSHA, pushed: brokerRewrittenSHA}
	res, err := exec.runKick(context.Background(), newBranchKickSpec(t), state)
	if !errors.Is(err, errBrokerRewrote) || res.PRWithheld == "" {
		t.Fatalf("err = %v, withheld %q", err, res.PRWithheld)
	}
	if len(runner.pushes) != 0 {
		t.Errorf("pushed after a rewritten broker push: %v", runner.pushes)
	}
}

// A target-PR kick whose PR head the broker moved: the post-kick re-check
// expects the broker's commit as the head (so it is not mistaken for
// someone else's push), and the push is leased on it.
func TestPostKickTargetPRFollowsTheBrokerPush(t *testing.T) {
	runner := &targetRunner{}
	moved := ownTargetPR()
	moved.HeadSHA = brokerPushedSHA
	reader := &fakeTargetReader{answers: []crux.PRPushTarget{ownTargetPR(), moved}}
	exec := &SandboxExecutor{
		Runner: runner, Launcher: sandboxFakeLauncher{}, Minter: sandboxFakeMinter{}, PushEnabled: true,
		PRClient: &countingPR{}, PRTargetReader: reader, Logger: discardLogger(),
	}
	state := &substrateBrokerState{tip: brokerPushedSHA, pushed: brokerPushedSHA}
	_, err := exec.runKick(context.Background(), SandboxKickSpec{
		Agent: targetAgent, AgentConfig: configSnapshot{Backend: "claude"}, Message: "fix the red PR",
		Org: "o", Repo: "r", WorkspaceDir: t.TempDir(), Image: "img",
		TargetPR: targetPRNumber, TargetPRSource: sandboxTargetSourceFixFirst,
	}, state)
	if err != nil {
		t.Fatalf("runKick: %v", err)
	}
	joined := strings.Join(runner.pushArgs, " ")
	if !strings.Contains(joined, "--force-with-lease=refs/heads/"+targetBranch+":"+brokerPushedSHA) {
		t.Errorf("push %q is not leased on the broker's commit", joined)
	}

	// Without the broker's record the same moved head is someone else's
	// push, and nothing is pushed.
	runner2 := &targetRunner{}
	reader2 := &fakeTargetReader{answers: []crux.PRPushTarget{ownTargetPR(), moved}}
	exec.Runner, exec.PRTargetReader = runner2, reader2
	if _, err := exec.runKick(context.Background(), SandboxKickSpec{
		Agent: targetAgent, AgentConfig: configSnapshot{Backend: "claude"}, Message: "fix the red PR",
		Org: "o", Repo: "r", WorkspaceDir: t.TempDir(), Image: "img",
		TargetPR: targetPRNumber, TargetPRSource: sandboxTargetSourceFixFirst,
	}, &substrateBrokerState{}); !errors.Is(err, ErrSandboxTargetPRRefused) || runner2.pushed() {
		t.Errorf("a moved head without a broker push: err = %v, pushed %v", err, runner2.pushed())
	}
}

// A kick that fails after the broker published still reports the branch
// and the PR, so a PR that exists is never lost from the run record.
func TestRunReportsBrokerWritesOnFailure(t *testing.T) {
	exec := &SandboxExecutor{Runner: &sandboxFakeRunner{}, Launcher: brokerWritingLauncher{}, PushEnabled: true, Minter: sandboxFakeMinter{}, Logger: discardLogger()}
	spec := newBranchKickSpec(t)
	spec.Runtime = config.SandboxRuntimeSubstrate
	spec.SubstrateBroker = &SubstrateBrokerInstall{Registry: &substratebroker.Registry{}, Host: "hive.example.test", Port: 443, Audience: "aud", TokenLifetime: time.Duration(600) * time.Second, Atespaces: []string{"hive"}}
	res, err := exec.Run(context.Background(), spec)
	if err == nil {
		t.Fatal("the failing launcher did not fail the kick")
	}
	if res.PR == nil || res.PR.Number != 9 || res.Broker == nil || !res.Broker.Pushed || res.Broker.Commit != brokerPushedSHA {
		t.Errorf("result lost the broker's writes: PR %+v broker %+v", res.PR, res.Broker)
	}
}

// brokerWritingLauncher plays an actor that published through the broker
// and then crashed.
type brokerWritingLauncher struct{}

func (brokerWritingLauncher) Run(_ context.Context, spec sandbox.LaunchSpec) (sandbox.Result, error) {
	if spec.Broker != nil {
		if w, ok := spec.Broker.Writer.(*substrateBrokerWriter); ok {
			w.state.mu.Lock()
			w.state.tip, w.state.pushed = brokerPushedSHA, brokerPushedSHA
			w.state.pr = &crux.PRResult{Number: 9}
			w.state.mu.Unlock()
		}
	}
	return sandbox.Result{ExitCode: 1}, errors.New("actor crashed")
}
