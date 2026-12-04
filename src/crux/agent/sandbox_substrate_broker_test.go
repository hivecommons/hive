package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

// brokerRunner is a fake git for the broker writer: the kick's clone and the
// bundle fetch, then sandboxFakeRunner's push path.
type brokerRunner struct {
	sandboxFakeRunner
	mu       sync.Mutex
	fetchErr error
	fetches  []string
}

func (r *brokerRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	effective := stripGitConfigArgs(args)
	joined := strings.Join(effective, " ")
	switch {
	case len(effective) > 0 && effective[0] == "fetch":
		r.mu.Lock()
		r.fetches = append(r.fetches, joined)
		r.mu.Unlock()
		if r.fetchErr != nil {
			return []byte("fatal: couldn't find remote ref"), r.fetchErr
		}
		return nil, nil
	case strings.HasPrefix(joined, "rev-parse --verify refs/heads/"):
		return []byte("headsha\n"), nil
	}
	return r.sandboxFakeRunner.Run(ctx, dir, env, name, args...)
}

// testBundle starts like a real v2 bundle; the fake git ignores the rest.
const testBundle = "# v2 git bundle\nabc refs/heads/hive/coder/1\n\nPACK"

func brokerTestWriter(e *SandboxExecutor, mut func(*SandboxKickSpec)) *substrateBrokerWriter {
	spec := SandboxKickSpec{Agent: "coder", Org: "o", Repo: "r", Branch: "hive/coder/1", BaseRef: "main", Runtime: config.SandboxRuntimeSubstrate}
	if mut != nil {
		mut(&spec)
	}
	return &substrateBrokerWriter{e: e, spec: spec, workspace: "/unused", baseSHA: "basesha", state: &substrateBrokerState{}}
}

func TestBrokerWriterRefusesKicksThatMayNotPush(t *testing.T) {
	for name, tc := range map[string]struct {
		e   *SandboxExecutor
		mut func(*SandboxKickSpec)
	}{
		"push disabled": {&SandboxExecutor{Minter: sandboxFakeMinter{}}, nil},
		"no minter":     {&SandboxExecutor{PushEnabled: true}, nil},
		"review kick":   {&SandboxExecutor{PushEnabled: true, Minter: sandboxFakeMinter{}}, func(s *SandboxKickSpec) { s.ReviewPRs = []int{3} }},
	} {
		runner := &brokerRunner{}
		tc.e.Runner = runner
		w := brokerTestWriter(tc.e, tc.mut)
		_, err := w.Push(context.Background(), strings.NewReader(testBundle))
		if !errors.Is(err, substratebroker.ErrWriteRefused) {
			t.Errorf("%s: push err = %v", name, err)
		}
		if _, err := w.OpenPR(context.Background(), substratebroker.PRRequest{Title: "t"}); !errors.Is(err, substratebroker.ErrWriteRefused) {
			t.Errorf("%s: PR err = %v", name, err)
		}
		if runner.pushed || len(runner.envs) != 0 {
			t.Errorf("%s: git ran for a kick that may not push", name)
		}
	}
}

// Only the kick's own branch is taken from the bundle, as a fast-forward; a
// bundle without it is refused before anything is pushed.
func TestBrokerWriterTakesOnlyTheKickBranch(t *testing.T) {
	runner := &brokerRunner{fetchErr: errors.New("exit 128")}
	runner.revParse = 1
	e := &SandboxExecutor{Runner: runner, PushEnabled: true, Minter: sandboxFakeMinter{}}
	_, err := brokerTestWriter(e, nil).Push(context.Background(), strings.NewReader(testBundle))
	if !errors.Is(err, substratebroker.ErrWriteRefused) || runner.pushed {
		t.Fatalf("bundle without the branch: err = %v, pushed %v", err, runner.pushed)
	}
	if reason := substratebroker.PublicReason(err); strings.Contains(reason, "fatal") {
		t.Errorf("git output reached the actor: %q", reason)
	}
	if len(runner.fetches) != 1 {
		t.Fatalf("fetches = %v", runner.fetches)
	}
	want := "refs/heads/hive/coder/1:refs/heads/hive/coder/1"
	if f := runner.fetches[0]; !strings.HasSuffix(f, " "+want) || strings.Contains(f, "+refs/") {
		t.Errorf("fetch %q, want only the non-forced refspec %s", f, want)
	}
}

func TestBrokerWriterPushThenPR(t *testing.T) {
	runner := &brokerRunner{}
	runner.commits, runner.revParse = 1, 1
	pr := &sandboxFakePR{}
	e := &SandboxExecutor{Runner: runner, PushEnabled: true, Minter: sandboxFakeMinter{}, PRClient: pr}
	w := brokerTestWriter(e, nil)
	if _, err := w.OpenPR(context.Background(), substratebroker.PRRequest{Title: "t"}); !errors.Is(err, substratebroker.ErrWriteRefused) || pr.called {
		t.Fatalf("PR before any push: err = %v, called %v", err, pr.called)
	}
	res, err := w.Push(context.Background(), strings.NewReader(testBundle))
	if err != nil {
		t.Fatal(err)
	}
	if !runner.pushed || res.Branch != "hive/coder/1" || res.SHA == "" {
		t.Fatalf("push: %+v, pushed %v", res, runner.pushed)
	}
	if tip, pushed, _, _ := w.state.snapshot(); tip != "headsha" || pushed != res.SHA {
		t.Errorf("state tip %q pushed %q", tip, pushed)
	}
	if _, err := w.OpenPR(context.Background(), substratebroker.PRRequest{Title: "  "}); !errors.Is(err, substratebroker.ErrWriteRefused) {
		t.Errorf("empty title: %v", err)
	}
	got, err := w.OpenPR(context.Background(), substratebroker.PRRequest{Title: "Fix", Body: "b"})
	if err != nil || got.Number != 1 || !pr.called {
		t.Fatalf("PR: %+v %v", got, err)
	}
	pr.called = false
	again, err := w.OpenPR(context.Background(), substratebroker.PRRequest{Title: "Fix"})
	if err != nil || !again.AlreadyExisted || pr.called {
		t.Errorf("second PR request: %+v %v, created again %v", again, err, pr.called)
	}
}

// A kick on an existing PR never opens one, and pushes only while the PR is
// still the agent's own at the expected head (the person's-PR rule).
func TestBrokerWriterTargetPRRules(t *testing.T) {
	runner := &brokerRunner{}
	runner.commits, runner.revParse = 1, 1
	own := crux.PRPushTarget{Number: targetPRNumber, State: "open", HeadRef: "hive/coder/1", HeadSHA: targetHeadSHA, HeadRepo: targetRepo, AuthorAgent: "coder"}
	person := own
	person.AuthorAgent = ""
	person.Author = "a-person"
	reader := &fakeTargetReader{answers: []crux.PRPushTarget{person}}
	e := &SandboxExecutor{Runner: runner, PushEnabled: true, Minter: sandboxFakeMinter{}, PRClient: &sandboxFakePR{}, PRTargetReader: reader}
	w := brokerTestWriter(e, func(s *SandboxKickSpec) {
		s.TargetPR, s.targetHead = targetPRNumber, targetHeadSHA
	})
	if _, err := w.OpenPR(context.Background(), substratebroker.PRRequest{Title: "t"}); !errors.Is(err, substratebroker.ErrWriteRefused) {
		t.Errorf("open PR on a target-PR kick: %v", err)
	}
	if _, err := w.Push(context.Background(), strings.NewReader(testBundle)); !errors.Is(err, substratebroker.ErrWriteRefused) || runner.pushed {
		t.Fatalf("a person's PR: err = %v, pushed %v", err, runner.pushed)
	}
	moved := own
	moved.HeadSHA = targetMovedSHA
	reader.answers, reader.reads = []crux.PRPushTarget{moved}, 0
	if _, err := w.Push(context.Background(), strings.NewReader(testBundle)); !errors.Is(err, substratebroker.ErrWriteRefused) || runner.pushed {
		t.Fatalf("a PR that moved: err = %v, pushed %v", err, runner.pushed)
	}
	reader.answers, reader.reads = []crux.PRPushTarget{own}, 0
	if _, err := w.Push(context.Background(), strings.NewReader(testBundle)); err != nil || !runner.pushed {
		t.Fatalf("own PR at the expected head: err = %v, pushed %v", err, runner.pushed)
	}
}

func TestSubstrateBrokerForIsOptInAndFallsBack(t *testing.T) {
	t.Cleanup(func() { SetSubstrateBroker(nil) })
	on := config.SandboxSubstrateConfig{Atespace: "hive", Broker: &config.SandboxSubstrateBrokerConfig{Enabled: true}}
	SetSubstrateBroker(nil)
	if in, why := substrateBrokerFor(on); in != nil || why == "" {
		t.Error("opted in without a running broker did not fall back with a reason")
	}
	SetSubstrateBroker(&SubstrateBrokerInstall{Registry: &substratebroker.Registry{}, Atespaces: []string{"hive"}})
	if in, why := substrateBrokerFor(config.SandboxSubstrateConfig{Atespace: "hive"}); in != nil || why != "" {
		t.Error("an agent that did not opt in got the broker")
	}
	if in, _ := substrateBrokerFor(on); in == nil {
		t.Error("an opted-in agent did not get the running broker")
	}
	other := on
	other.Atespace = "elsewhere"
	if in, why := substrateBrokerFor(other); in != nil || why == "" {
		t.Error("an agent in an atespace the broker refuses got it")
	}
	e := &SandboxExecutor{PushEnabled: true}
	spec := SandboxKickSpec{Org: "o", Repo: "r", Branch: "b", Runtime: config.SandboxRuntimeSubstrate, SubstrateBroker: substratebroker.CurrentInstall()}
	if l := e.brokerLaunch(spec, "/ws", "base", &substrateBrokerState{}); l == nil || l.Repo != "o/r" || l.Branch != "b" {
		t.Errorf("broker launch = %+v", l)
	}
	for name, mut := range map[string]func(*SandboxKickSpec, *SandboxExecutor){
		"job runtime": func(s *SandboxKickSpec, _ *SandboxExecutor) { s.Runtime = config.SandboxRuntimeJob },
		"review kick": func(s *SandboxKickSpec, _ *SandboxExecutor) { s.ReviewPRs = []int{1} },
		"no push":     func(_ *SandboxKickSpec, x *SandboxExecutor) { x.PushEnabled = false },
		"no install":  func(s *SandboxKickSpec, _ *SandboxExecutor) { s.SubstrateBroker = nil },
		// publish.verify runs after the kick; the broker would publish
		// before it, so such an agent stays on phase 2.
		"publish.verify": func(s *SandboxKickSpec, _ *SandboxExecutor) { s.PublishVerify = []string{"make test"} },
	} {
		s, x := spec, *e
		mut(&s, &x)
		if l := x.brokerLaunch(s, "/ws", "base", &substrateBrokerState{}); l != nil {
			t.Errorf("%s: got a broker launch", name)
		}
	}
}

// Only a git bundle is fetched: any other body (for example a gitfile
// pointing at another repository on hive's disk) is refused before git runs.
func TestBrokerWriterRefusesNonBundles(t *testing.T) {
	for name, body := range map[string]string{
		"gitfile":  "gitdir: /data/agents/other/.git\n",
		"empty":    "",
		"v1-ish":   "# v1 git bundle\n",
		"no break": "# v2 git bundl",
	} {
		runner := &brokerRunner{}
		e := &SandboxExecutor{Runner: runner, PushEnabled: true, Minter: sandboxFakeMinter{}}
		_, err := brokerTestWriter(e, nil).Push(context.Background(), strings.NewReader(body))
		if !errors.Is(err, substratebroker.ErrWriteRefused) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(runner.envs) != 0 || len(runner.fetches) != 0 {
			t.Errorf("%s: git ran on a body that is not a bundle", name)
		}
	}
}

// After a broker push whose commits the push broker rewrote, a later broker
// push cannot follow it and is refused with that reason, before any write.
func TestBrokerWriterRefusesAfterRewrittenPush(t *testing.T) {
	runner := &brokerRunner{}
	runner.commits, runner.revParse = 1, 1
	e := &SandboxExecutor{Runner: runner, PushEnabled: true, Minter: sandboxFakeMinter{}}
	w := brokerTestWriter(e, nil)
	w.state.tip, w.state.pushed = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	_, err := w.Push(context.Background(), strings.NewReader(testBundle))
	if !errors.Is(err, substratebroker.ErrWriteRefused) || !strings.Contains(substratebroker.PublicReason(err), "rewrote") || runner.pushed {
		t.Fatalf("err = %v, pushed %v", err, runner.pushed)
	}
}
