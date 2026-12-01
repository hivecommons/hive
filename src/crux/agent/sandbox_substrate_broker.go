package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/crux/sandbox"
	"github.com/hivecommons/hive/crux/sandbox/substratebroker"
)

// Substrate phase 3 (ADR-0026, hivecommons/hive#17933): a broker-enabled
// actor can ask hive to publish its branch and open its PR while the kick
// runs. The actor never holds a credential: atenet-egress injects an actor
// JWT, the broker (crux/sandbox/substratebroker) verifies it and finds this
// kick, and the writer below does the write with hive's own minter through
// the same pushbroker gates and PR client the post-kick push uses. The
// writer accepts only the kick's own branch from the actor's bundle, pushes
// only to the kick's repo, and refuses a review-only kick, a kick without
// push, and a target PR that is no longer the agent's own at the expected
// head (the person's-PR rule, hivecommons/hive#18574).

// SubstrateBrokerInstall is hive's running broker (substratebroker.Install).
type SubstrateBrokerInstall = substratebroker.Install

// SetSubstrateBroker installs (nil removes) hive's broker; see
// substratebroker.SetInstall.
func SetSubstrateBroker(in *SubstrateBrokerInstall) { substratebroker.SetInstall(in) }

// substrateBrokerFor returns the broker a kick of an agent with this
// substrate block may use, or nil with the reason it runs phase 2 instead.
func substrateBrokerFor(cfg config.SandboxSubstrateConfig) (*SubstrateBrokerInstall, string) {
	if !cfg.BrokerEnabled() {
		return nil, ""
	}
	in := substratebroker.CurrentInstall()
	if in == nil || in.Registry == nil {
		return nil, "the agent opts into the Substrate broker but hive has no broker running (see the boot log); the kick runs phase 2"
	}
	atespace := strings.TrimSpace(cfg.Atespace)
	if atespace == "" {
		atespace = sandbox.SubstrateDefaultAtespace
	}
	for _, a := range in.Atespaces {
		if a == atespace {
			return in, ""
		}
	}
	return nil, fmt.Sprintf("the agent's atespace %q is not one the broker accepts; the kick runs phase 2", atespace)
}

const (
	brokerGitTimeout   = 5 * time.Minute
	brokerTempPattern  = "hive-substrate-broker-*"
	brokerBundleName   = "push.bundle"
	brokerCheckoutName = "ws"
)

// substrateBrokerState is what broker writes during a kick leave for the
// post-kick push and PR. The zero value means nothing was written.
type substrateBrokerState struct {
	mu sync.Mutex
	// tip is the actor's commit the last broker push came from; pushed is
	// the commit that went out (the pushbroker may rewrite messages and
	// trailing blank lines, so the two can differ).
	tip, pushed  string
	pr           *crux.PRResult
	prAttributed bool
}

func (s *substrateBrokerState) snapshot() (tip, pushed string, pr *crux.PRResult, attributed bool) {
	if s == nil {
		return "", "", nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tip, s.pushed, s.pr, s.prAttributed
}

// substrateBrokerWriter is one kick's substratebroker.Writer.
type substrateBrokerWriter struct {
	e         *SandboxExecutor
	spec      SandboxKickSpec
	workspace string
	baseSHA   string
	state     *substrateBrokerState
}

func brokerRefusal(format string, args ...any) error {
	return substratebroker.Refusal(fmt.Sprintf(format, args...), nil)
}

func (w *substrateBrokerWriter) mayPush() error {
	switch {
	case w.spec.reviewOnly():
		return brokerRefusal("a review kick never pushes")
	case !w.e.PushEnabled || w.e.Minter == nil:
		return brokerRefusal("this kick may not push")
	}
	return nil
}

// Push publishes the kick's branch from the actor's bundle.
func (w *substrateBrokerWriter) Push(ctx context.Context, bundle io.Reader) (substratebroker.PushResult, error) {
	if err := w.mayPush(); err != nil {
		return substratebroker.PushResult{}, err
	}
	spec := w.spec
	repo := spec.Org + "/" + spec.Repo
	dir, err := os.MkdirTemp("", brokerTempPattern)
	if err != nil {
		return substratebroker.PushResult{}, fmt.Errorf("broker scratch dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	bundlePath := filepath.Join(dir, brokerBundleName)
	f, err := os.OpenFile(bundlePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return substratebroker.PushResult{}, err
	}
	if _, err := io.Copy(f, bundle); err != nil {
		_ = f.Close()
		// Returned wrapped so the broker can tell an oversized bundle.
		return substratebroker.PushResult{}, fmt.Errorf("reading the bundle: %w", err)
	}
	if err := f.Close(); err != nil {
		return substratebroker.PushResult{}, err
	}
	// Only a git bundle: any other file would make git fall back to its
	// local transport and read whatever repository the body points at.
	if err := checkBundleHeader(bundlePath); err != nil {
		return substratebroker.PushResult{}, err
	}

	gitCtx, cancel := context.WithTimeout(ctx, brokerGitTimeout)
	defer cancel()
	ws := filepath.Join(dir, brokerCheckoutName)
	git := func(cwd string, args ...string) error {
		full := append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "transfer.fsckObjects=true", "-c", "fetch.fsckObjects=true"}, args...)
		out, err := w.e.runner().Run(gitCtx, cwd, pushbroker.PushEnv(os.Environ()), "git", full...)
		if err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	// A fresh checkout of the kick's branch as hive prepared it, so the
	// actor's bundle can only add commits on top of the kick's start point.
	if err := git(dir, "clone", "--quiet", "--no-checkout", "--single-branch", "--branch", spec.Branch, "--", w.workspace, ws); err != nil {
		return substratebroker.PushResult{}, err
	}
	// Only the kick's branch is taken from the bundle, and only as a
	// fast-forward: any other ref it carries is ignored, and a rewritten
	// history is refused here and again by the pushbroker.
	ref := "refs/heads/" + spec.Branch
	if err := git(ws, "fetch", "--quiet", "--no-tags", "--update-head-ok", "--", bundlePath, ref+":"+ref); err != nil {
		return substratebroker.PushResult{}, substratebroker.Refusal("the bundle must carry "+ref+" as a fast-forward of the kick's start point", err)
	}
	if err := git(ws, "reset", "--quiet", "--hard", ref); err != nil {
		return substratebroker.PushResult{}, err
	}
	expected := pushbroker.ForgeRepoURL(spec.ForgeBaseURL, repo)
	if expected == "" {
		return substratebroker.PushResult{}, brokerRefusal("repo %s has no push URL", repo)
	}
	if err := git(ws, "remote", "set-url", "origin", expected); err != nil {
		return substratebroker.PushResult{}, err
	}
	tipOut, err := w.e.runner().Run(gitCtx, ws, pushbroker.PushEnv(os.Environ()), "git", "rev-parse", "--verify", ref)
	if err != nil {
		return substratebroker.PushResult{}, fmt.Errorf("reading the bundle tip: %w", err)
	}
	tip := strings.TrimSpace(string(tipOut))

	// The lease: a target PR's head as hive checked it out, or what the
	// last broker push left there; for a new branch, the last broker push.
	prevTip, pushed, _, _ := w.state.snapshot()
	if pushed != "" && prevTip != pushed {
		return substratebroker.PushResult{}, brokerRefusal("the last broker push rewrote its commits (%s became %s), so later commits cannot follow it; hive publishes the rest after the kick if they build on %s", shortCommit(prevTip), shortCommit(pushed), shortCommit(pushed))
	}
	lease := pushed
	if spec.TargetPR > 0 {
		if lease == "" {
			lease = spec.targetHead
		}
		// The person's-PR rule: still this agent's own open PR, on the same
		// branch, at the head hive expects.
		recheck := spec
		recheck.targetHead = lease
		if err := w.e.recheckTargetPR(gitCtx, recheck); err != nil {
			return substratebroker.PushResult{}, substratebroker.Refusal(err.Error(), err)
		}
	}
	var appBotUserID int64
	if spec.appBotUserID != nil {
		appBotUserID = spec.appBotUserID()
	}
	broker := &pushbroker.Broker{
		Workspace:     ws,
		Branch:        spec.Branch,
		BaseRef:       w.baseSHA,
		Repo:          repo,
		AgentName:     spec.Agent,
		AppBotUserID:  appBotUserID,
		AppBotLogin:   spec.appBotLogin,
		Remote:        pushbroker.DefaultRemote,
		Minter:        w.e.Minter,
		Runner:        w.e.runner(),
		Logger:        w.e.Logger,
		Mutation:      w.e.Mutation,
		LeaseSHA:      lease,
		RemoteBaseURL: spec.ForgeBaseURL,
	}
	bres, err := broker.Run(gitCtx)
	if err != nil {
		// The pushbroker's own refusals are hive-written and scrubbed of the
		// token; git's tail is not shown to the actor.
		return substratebroker.PushResult{}, substratebroker.Refusal("the push broker refused the branch", err)
	}
	if !bres.Pushed {
		return substratebroker.PushResult{}, brokerRefusal("nothing was pushed")
	}
	w.state.mu.Lock()
	w.state.tip, w.state.pushed = tip, bres.Commit
	w.state.mu.Unlock()
	return substratebroker.PushResult{Branch: spec.Branch, SHA: bres.Commit}, nil
}

// OpenPR opens the kick's PR from the branch a broker push published.
func (w *substrateBrokerWriter) OpenPR(ctx context.Context, req substratebroker.PRRequest) (substratebroker.PRResult, error) {
	if err := w.mayPush(); err != nil {
		return substratebroker.PRResult{}, err
	}
	spec := w.spec
	if spec.TargetPR > 0 {
		return substratebroker.PRResult{}, brokerRefusal("this kick adds commits to #%d; there is no PR to open", spec.TargetPR)
	}
	if w.e.PRClient == nil {
		return substratebroker.PRResult{}, brokerRefusal("this kick may not open a PR")
	}
	_, pushed, pr, _ := w.state.snapshot()
	if pr != nil {
		return substratebroker.PRResult{Number: pr.Number, URL: pr.URL, AlreadyExisted: true}, nil
	}
	if pushed == "" {
		return substratebroker.PRResult{}, brokerRefusal("push the branch through the broker first")
	}
	title := truncateRunes(strings.TrimSpace(req.Title), sandboxPRTitleMaxLen)
	if title == "" {
		return substratebroker.PRResult{}, brokerRefusal("a PR title is required")
	}
	body := truncateRunes(strings.TrimSpace(req.Body), sandboxPRBodyMaxLen)
	repo := spec.Org + "/" + spec.Repo
	var res crux.PRResult
	var err error
	attributed := false
	if creator, ok := w.e.PRClient.(crux.AgentPRCreator); ok {
		res, err = creator.CreateAgentPR(ctx, spec.Agent, repo, spec.Branch, spec.BaseRef, title, body)
		attributed = err == nil
	} else {
		res, err = w.e.PRClient.CreatePR(ctx, repo, spec.Branch, spec.BaseRef, title, body)
	}
	if err != nil {
		return substratebroker.PRResult{}, substratebroker.Refusal("opening the PR failed", err)
	}
	w.state.mu.Lock()
	w.state.pr, w.state.prAttributed = &res, attributed
	w.state.mu.Unlock()
	return substratebroker.PRResult{Number: res.Number, URL: res.URL, AlreadyExisted: res.AlreadyExisted}, nil
}

// Run runs one sandboxed kick (runKick). Whatever the broker published
// during the run is reported on every outcome, so a branch or PR that exists
// is never lost from the run record, even when a later gate fails.
func (e *SandboxExecutor) Run(ctx context.Context, spec SandboxKickSpec) (SandboxKickResult, error) {
	state := &substrateBrokerState{}
	res, err := e.runKick(ctx, spec, state)
	_, pushed, pr, attributed := state.snapshot()
	if pushed != "" && res.Broker == nil {
		res.Broker = &pushbroker.Result{Repo: spec.Org + "/" + spec.Repo, Branch: res.Branch, Remote: pushbroker.DefaultRemote, Commit: pushed, Pushed: true}
	}
	if pr != nil && res.PR == nil {
		res.PR, res.PRAttributed = pr, attributed
	}
	if err != nil && (pushed != "" || pr != nil) && e.Logger != nil {
		e.Logger.Warn("substrate broker published during a kick that then failed", "agent", spec.Agent, "branch", res.Branch, "sha", pushed, "error", err)
	}
	return res, err
}

// brokerLaunch builds the kick's broker registration, or nil for phase 2.
// A kick whose publish.verify gate is configured gets none: that gate runs
// only after the kick, and the broker would publish before it.
func (e *SandboxExecutor) brokerLaunch(spec SandboxKickSpec, workspace, baseSHA string, state *substrateBrokerState) *sandbox.BrokerLaunch {
	in := spec.SubstrateBroker
	if in == nil || spec.Runtime != config.SandboxRuntimeSubstrate || spec.reviewOnly() || !e.PushEnabled {
		return nil
	}
	if len(spec.PublishVerify) > 0 {
		if e.Logger != nil {
			e.Logger.Warn("substrate broker not used: this agent's publish.verify gate runs after the kick, so it publishes then (phase 2)", "agent", spec.Agent)
		}
		return nil
	}
	return &sandbox.BrokerLaunch{
		Registry: in.Registry,
		Repo:     spec.Org + "/" + spec.Repo,
		Branch:   spec.Branch,
		Writer:   &substrateBrokerWriter{e: e, spec: spec, workspace: workspace, baseSHA: baseSHA, state: state},
		// What the actor's EgressPolicy rule and environment point at.
		Host:          in.Host,
		Port:          in.Port,
		Audience:      in.Audience,
		TokenLifetime: in.TokenLifetime,
	}
}

// bundleHeaders are the first lines git writes for a v2 or v3 bundle.
var bundleHeaders = []string{"# v2 git bundle\n", "# v3 git bundle\n"}

const bundleHeaderMax = 16

// checkBundleHeader refuses a file that does not start with a git bundle
// header.
func checkBundleHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, bundleHeaderMax)
	n, _ := io.ReadFull(f, head)
	for _, h := range bundleHeaders {
		if strings.HasPrefix(string(head[:n]), h) {
			return nil
		}
	}
	return brokerRefusal("the body is not a git bundle (git bundle create)")
}

// errBrokerRewrote is returned when the actor kept committing after a broker
// push whose commits the pushbroker rewrote: the later commits do not
// descend from what is on the remote.
var errBrokerRewrote = errors.New("the branch was published during the run with rewritten commits, and the kick's later commits do not descend from them")
