package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueshape"
	"github.com/hivecommons/hive/pkg/prosefilter"
	"github.com/hivecommons/hive/pkg/reviewgate"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The forge request relay (hivecommons/hive#19670, #19494 item 5).
//
// Agents never write to a forge directly: they drop a request file and a hive
// relay performs the write. On a GitHub hive those relays are methods of
// *github.Client. A forge-only hive has no GitHub client, so they never start
// and every `hive-open-pr` / `hive-issue` request waits forever. This relay
// serves the same request directories on such a hive, through pkg/forge.
//
// It is deliberately narrower than the GitHub relays and fails closed where
// a GitHub gate cannot be reproduced:
//
//   - Every request is authorized with the manager's own gate (the file's
//     owning UID must be the claimed agent, and the agent must be allowed the
//     write at the hive's ACMM level). A nil authorizer denies everything.
//   - The repo must be one of project.repos, off GitHub, not paused, and in
//     the agent's scope.
//   - A pull request must be allowed by the repo's open-PRs mode
//     (repo_policies[].open_prs, repo_open_prs.go), as on GitHub.
//   - A non-default PR base is checked against change requests in all states;
//     a person's branch is refused unless its PR requires a merge commit. A
//     change request this relay opened itself, per its own record
//     (forge_relay_opened.go, #20826), may be stacked on.
//   - Every pull request opened here carries the ready-for-review gate label,
//     so a human releases it. The GitHub relay's self-authorization,
//     reporter-trust and duplicate-claim checks read GitHub data and are not
//     ported; the label holds the PR in their place.
//   - Issue kinds served: issue, comment and label. No request may add or
//     remove a hive-controlled label (the hold labels and
//     github.ReservedLabelForAgents). Other kinds are rejected with a reason
//     so the agent does not wait on them.
//   - A forge 4xx (other than 408 and 429) is final; other failures are
//     retried a bounded number of times.
//   - Push-branch requests are served, and merge requests and every review
//     event but record_verdict are answered with a reason
//     (forge_push_relay.go, #19916). record_verdict is served with the GitHub
//     review watcher's admission checks (forge_review_relay.go, #20292),
//     from reviewDir and from sandbox review spools (#20308).
//
// Agent-written titles and bodies pass through prosefilter before they are
// sent, as on the GitHub relays.
//
// Results are written next to the request as <name>.result.json with the
// GitHub relays' response shapes, and a consumed request is removed (success)
// or renamed .denied / .rejected / .bad / .failed, as on GitHub.

const (
	// forgeRelayPollInterval matches the GitHub PR relay's cadence.
	forgeRelayPollInterval = 10 * time.Second
	// forgeRelayMaxAttempts bounds retries of a transient forge failure
	// before the request is quarantined as .failed.
	forgeRelayMaxAttempts = 5
)

// forgeRelayWriter is what the relay needs from a forge adapter.
type forgeRelayWriter interface {
	forge.IssueWriter
	RemoveLabel(ctx context.Context, repo string, number int, label string) error
	forge.IssueCreator
	forge.ChangeRequestCreator
}

// forgeRelayWriterForRepo builds the writer for a repo on a non-GitHub forge,
// with the same URL, token and token-host rules as forgeListerForRepo. It is
// a variable so tests can substitute a fake.
var forgeRelayWriterForRepo = func(cfg *config.Config, repo string) (forgeRelayWriter, error) {
	l, err := forgeListerForRepo(cfg, repo)
	if err != nil {
		return nil, err
	}
	w, ok := l.(forgeRelayWriter)
	if !ok {
		return nil, fmt.Errorf("the %s adapter cannot create issues or pull requests", cfg.ForgeKindForRepo(repo))
	}
	return w, nil
}

type forgeRequestRelay struct {
	cfg        func() *config.Config
	prAuthz    github.PRRequestAuthorizer
	issueAuthz github.IssueRequestAuthorizer
	prDir      string
	issueDir   string
	now        func() time.Time
	logger     *slog.Logger
	attempts   map[string]int
	// openPRs is the per-repo open-PRs gate (repo_open_prs.go): the repo's
	// mode and, when the PR may not open, why.
	openPRs func(agent, repo string, issues []int, via string) (string, string)

	// The push-branch, review and merge queues (forge_push_relay.go, #19916).
	pushAuthz          github.PushBranchRequestAuthorizer
	pushRemote         pushbroker.ForgeRemoteResolver
	pushAudit          func(github.AuditRecord)
	pushAppBotIdentity func() (int64, string)
	pushDir            string
	reviewDir          string
	mergeDir           string
	queuesReady        bool

	// record_verdict on the review queue (forge_review_relay.go, #20292).
	// Without reviewAuthz every verdict is denied (fail closed).
	reviewAuthz github.ReviewRequestAuthorizer
	verdicts    *github.Client

	// The clone queue (forge_clone_relay.go, #19997).
	cloneAuthz forgeCloneAuthorizer
	cloneDir   string

	// The read queue (forge_read_relay.go, #20230). It is served with
	// cloneAuthz.
	readDir string

	// openedPath is the hive-written record of change requests this relay
	// opened, the PR base gate's proof of hive authorship (#20826).
	openedPath string
}

func newForgeRequestRelay(cfg func() *config.Config, prAuthz github.PRRequestAuthorizer, issueAuthz github.IssueRequestAuthorizer, logger *slog.Logger) *forgeRequestRelay {
	return &forgeRequestRelay{
		cfg:        cfg,
		prAuthz:    prAuthz,
		issueAuthz: issueAuthz,
		prDir:      github.PRRequestDir,
		issueDir:   github.IssueRequestDir,
		now:        time.Now,
		logger:     logger,
		attempts:   map[string]int{},
		openPRs:    hiveOpenPRsGate(cfg, logger),
		pushRemote: forgeRemoteResolver(cfg),
		pushDir:    github.PushBranchRequestDir,
		reviewDir:  github.ReviewRequestDir,
		mergeDir:   github.MergeRequestDir,
		cloneDir:   forgeCloneRequestDir,
		readDir:    forgeReadRequestDir,
		openedPath: forgeRelayOpenedPath,
		verdicts:   newForgeVerdictClient(cfg, logger),
	}
}

// startForgeRequestRelay runs the relay until ctx is done. The returned
// channel closes when the loop has exited.
func startForgeRequestRelay(ctx context.Context, r *forgeRequestRelay) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(forgeRelayPollInterval)
		defer t.Stop()
		r.logger.Debug("forge request relay started; idle unless a repo is off GitHub", "pr_dir", r.prDir, "issue_dir", r.issueDir)
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ctx.Err() != nil {
					return
				}
				r.scanOnce(ctx)
			}
		}
	}()
	return done
}

// scanOnce handles every pending request in every queue once.
//
// On a forge-only hive it serves every queue. On a mixed hive it serves only
// the requests the GitHub watchers leave for it (scanMixedOnce). On any other
// hive it does nothing. The config is read on each scan, so a reload that
// puts every repo on GitHub hands the queues back to the GitHub relays
// instead of this relay refusing their requests.
func (r *forgeRequestRelay) scanOnce(ctx context.Context) {
	cfg := r.cfg()
	if hiveMixesForges(cfg) {
		r.scanMixedOnce(ctx)
		return
	}
	if cfg == nil || !cfg.AllReposOffGitHub() {
		return
	}
	// Pushes first: an agent that drops a push and then a PR for the same
	// branch in one tick gets the branch published before the PR is opened.
	r.ensureQueueDirs()
	now := time.Now()
	for _, dir := range []string{r.pushDir, r.prDir, r.issueDir, r.reviewDir, r.mergeDir, r.readDir, r.cloneDir} {
		github.SweepSettledRequestFiles(r.logger, dir, github.SettledRequestTTL, now)
	}
	for _, path := range pendingRequestFiles(r.pushDir) {
		r.handlePushBranch(ctx, path)
	}
	// Reads before clones: a clone can hold the scan for minutes, and
	// hive-gh gives up on a read the relay has not answered in a few polls.
	r.serveReadQueue(ctx)
	r.serveCloneQueue(ctx)
	for _, path := range pendingRequestFiles(r.prDir) {
		r.handlePR(ctx, path)
	}
	for _, path := range pendingRequestFiles(r.issueDir) {
		r.handleIssue(ctx, path)
	}
	for _, path := range pendingRequestFiles(r.reviewDir) {
		r.handleReviewRequest(ctx, path)
	}
	r.serveSandboxReviewSpools(ctx)
	for _, path := range pendingRequestFiles(r.mergeDir) {
		r.handleMergeRequest(path)
	}
}

// scanMixedOnce serves, on a mixed hive, the pr, push-branch, issue and
// review requests the GitHub watchers leave in place because their repo is on
// another forge (requestRepoOnGitHub, hivecommons/hive#22102), so each of
// them is answered. Every other request stays with the GitHub watchers, which
// also own the queue dirs and their sweeps. Merge requests are not read here:
// the merge watcher lands every non-GitHub repo's merge through the forge
// merge selector. The clone and read queues and the sandbox spools stay
// forge-only.
func (r *forgeRequestRelay) scanMixedOnce(ctx context.Context) {
	left := requestRepoOnGitHub(r.cfg)
	theirs := func(path string) bool { return r.leftForForge(path, left) }
	for _, path := range pendingRequestFiles(r.pushDir) {
		if theirs(path) {
			r.handlePushBranch(ctx, path)
		}
	}
	for _, path := range pendingRequestFiles(r.prDir) {
		if theirs(path) {
			r.handlePR(ctx, path)
		}
	}
	for _, path := range pendingRequestFiles(r.issueDir) {
		if theirs(path) {
			r.handleIssue(ctx, path)
		}
	}
	for _, path := range pendingRequestFiles(r.reviewDir) {
		if theirs(path) {
			r.handleReviewRequest(ctx, path)
		}
	}
}

// leftForForge reports whether the GitHub watchers leave the request at path
// for this relay: it names a repo and onGitHub says that repo is not on
// GitHub. A file that cannot be read or decoded stays with the watchers,
// which quarantine it.
func (r *forgeRequestRelay) leftForForge(path string, onGitHub github.RequestRepoOnGitHub) bool {
	data, err := github.ReadRequestFile(path)
	if err != nil {
		return false
	}
	var req struct {
		Repo string `json:"repo"`
	}
	if json.Unmarshal(data, &req) != nil {
		return false
	}
	repo := strings.TrimSpace(req.Repo)
	return repo != "" && !onGitHub(repo)
}

func pendingRequestFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".result.json") {
			continue
		}
		out = append(out, filepath.Join(dir, name))
	}
	return out
}

// readRequest reads and decodes a request file. ok=false means the caller
// stops: the file vanished, was unsafe (quarantined), is a torn write (left
// for the next scan), or was malformed (quarantined with a result).
func (r *forgeRequestRelay) readRequest(path string, into any, writeBad func(string)) bool {
	data, err := github.ReadRequestFile(path)
	if err != nil {
		if github.IsRequestFileRejected(err) {
			_ = os.Rename(path, path+".rejected")
			r.logger.Warn("forge request relay: REJECTED (unsafe file)", "path", path, "reason", err.Error())
		}
		return false
	}
	if err := json.Unmarshal(data, into); err != nil {
		if github.RequestFileTorn(path, r.now()) {
			return false
		}
		writeBad("invalid JSON: " + err.Error())
		_ = os.Rename(path, path+".bad")
		r.logger.Warn("forge request relay: bad request file quarantined", "path", path, "error", err.Error())
		return false
	}
	return true
}

// requestRepoOnGitHub is the GitHub request watchers' per-request repo check
// (hivecommons/hive#22102). On a mixed hive it is cfg.RepoOnGitHub, so a
// request for a repo on another forge is left for this relay, which serves
// it (scanMixedOnce); on any other hive, or with no config, it admits every
// repo, as before.
func requestRepoOnGitHub(cfgFn func() *config.Config) github.RequestRepoOnGitHub {
	return func(repo string) bool {
		cfg := cfgFn()
		if !hiveMixesForges(cfg) {
			return true
		}
		return cfg.RepoOnGitHub(repo)
	}
}

// repoRefusal is why repo may not receive agent writes through this relay,
// or "" when it may.
func repoRefusal(cfg *config.Config, agent, repo string) string {
	repo = strings.TrimSpace(repo)
	managed := false
	for _, r := range cfg.Project.Repos {
		if strings.EqualFold(r, repo) || strings.EqualFold(cfg.Project.Org+"/"+r, repo) {
			managed = true
			break
		}
	}
	switch {
	case !managed:
		return fmt.Sprintf("repo %q is not managed by this hive", repo)
	case cfg.RepoOnGitHub(repo):
		return fmt.Sprintf("repo %q is on GitHub; the forge relay serves only repos on another forge", repo)
	case cfg.IsRepoPaused(repo):
		return github.RepoPausedReason(repo)
	case !cfg.AgentServesRepo(agent, repo):
		return github.AgentRepoScopeReason(agent, repo)
	}
	return ""
}

func (r *forgeRequestRelay) stamp() string { return r.now().UTC().Format(time.RFC3339) }

func writeRelayResult(reqPath string, resp any) {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	if b, err := json.MarshalIndent(resp, "", "  "); err == nil {
		_ = github.WriteRequestResult(out, b)
	}
}

// settle records the outcome of a request: success removes it, a refusal
// renames it with suffix, and a transient failure leaves it for a bounded
// number of retries.
func (r *forgeRequestRelay) settle(path, suffix string, transient bool) {
	switch {
	case suffix == "" && !transient:
		delete(r.attempts, path)
		_ = os.Remove(path)
	case transient:
		r.attempts[path]++
		if r.attempts[path] >= forgeRelayMaxAttempts {
			delete(r.attempts, path)
			_ = os.Rename(path, path+".failed")
			r.logger.Error("forge request relay: request exceeded its retries, quarantined", "path", path)
		}
	default:
		delete(r.attempts, path)
		_ = os.Rename(path, path+suffix)
	}
}

// forgeRepoChangeRequestsForSource must include every state, or fail closed.
var forgeRepoChangeRequestsForSource = func(ctx context.Context, cfg *config.Config, repo, branch string) ([]forge.ChangeRequest, error) {
	l, err := forgeListerForRepo(cfg, repo)
	if err != nil {
		return nil, err
	}
	reader, ok := l.(interface {
		ListChangeRequestsForSource(context.Context, string, string) ([]forge.ChangeRequest, error)
	})
	if !ok {
		return nil, fmt.Errorf("forge cannot list change requests in all states")
	}
	return reader.ListChangeRequestsForSource(ctx, repo, branch)
}

func (r *forgeRequestRelay) handlePR(ctx context.Context, path string) {
	var req github.PRRequest
	fail := func(msg string) { writeRelayResult(path, github.PRResponse{OK: false, Error: msg, At: r.stamp()}) }
	if !r.readRequest(path, &req, fail) {
		return
	}
	if r.prAuthz == nil {
		fail("authorization denied: no authorizer configured (fail closed)")
		r.settle(path, ".denied", false)
		return
	}
	if err := r.prAuthz(req.Agent, github.RequestFileOwnerUID(path)); err != nil {
		fail("authorization denied: " + err.Error())
		r.settle(path, ".denied", false)
		r.logger.Warn("forge request relay: PR DENIED (policy)", "agent", req.Agent, "repo", req.Repo, "reason", err.Error())
		return
	}
	cfg := r.cfg()
	if reason := repoRefusal(cfg, req.Agent, req.Repo); reason != "" {
		fail("PR repo rejected: " + reason)
		r.settle(path, ".rejected", false)
		return
	}
	if r.openPRs != nil {
		if mode, reason := r.openPRs(req.Agent, req.Repo, req.IssueN, "forge-relay"); reason != "" {
			auditOpenPRsRefusal(req.Agent, req.Repo, mode, "forge-relay", reason)
			fail("PR " + github.GateOpenPRs + " rejected: " + reason)
			r.settle(path, ".rejected", false)
			r.logger.Warn("forge request relay: PR REJECTED (open-prs)", "agent", req.Agent, "repo", req.Repo, "mode", mode, "reason", reason)
			return
		}
	}
	if reason := github.InvalidPRHeadReason(req.Head); reason != "" {
		fail("PR head rejected: " + reason)
		r.settle(path, ".rejected", false)
		return
	}
	if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Body) == "" {
		fail("PR body rejected: a pull request needs a title and a body")
		r.settle(path, ".rejected", false)
		return
	}
	// A person's closed PR may be reopened after the stacked PR merges.
	base := strings.TrimPrefix(strings.TrimSpace(req.Base), "refs/heads/")
	if base != "" {
		def, err := forgeRepoDefaultBranch(ctx, cfg, req.Repo)
		if err != nil {
			fail("PR " + github.GatePersonPRBase + " check: could not resolve the default branch: " + err.Error())
			r.settle(path, "", true)
			return
		}
		if base != def {
			crs, err := forgeRepoChangeRequestsForSource(ctx, cfg, req.Repo, base)
			if err != nil {
				fail("PR " + github.GatePersonPRBase + " check: could not list change requests: " + err.Error())
				r.settle(path, "", true)
				return
			}
			for _, cr := range crs {
				if cr.Number <= 0 || strings.TrimSpace(cr.Author) == "" {
					fail("PR " + github.GatePersonPRBase + " check: change request has no number or author")
					r.settle(path, "", true)
					return
				}
				if stagelabels.HasMergeCommitLabel(cr.Labels) {
					continue
				}
				// Configured forge account names can be personal PAT users, so
				// they are not proof that the hive opened this change request;
				// only the relay's own record is (forge_relay_opened.go).
				hive, err := forgeOpenedByHive(r.openedPath, forgeOpenedKey(cfg, req.Repo, cr.Number, base))
				if err != nil {
					fail("PR " + github.GatePersonPRBase + " check: could not read the hive's change request record: " + err.Error())
					r.settle(path, "", true)
					return
				}
				if hive {
					continue
				}
				fail(fmt.Sprintf("PR %s rejected: base %q is the source branch of #%d opened by %s; hive lanes may not stack work on a person's PR branch. Use the default branch or ask a maintainer to add %s", github.GatePersonPRBase, base, cr.Number, cr.Author, stagelabels.MergeCommitLabel))
				r.settle(path, ".rejected", false)
				return
			}
		}
	}
	w, err := forgeRelayWriterForRepo(cfg, req.Repo)
	if err != nil {
		fail("PR forge unavailable: " + err.Error())
		r.settle(path, ".rejected", false)
		return
	}
	ref, err := w.CreateChangeRequest(ctx, req.Repo, forge.ChangeRequestSpec{
		Head:   req.Head,
		Base:   req.Base,
		Title:  prosefilter.SanitizeTitle(req.Title),
		Body:   github.NeutralizeSlashCommands(prosefilter.StripAgentAttribution(prosefilter.Sanitize(req.Body))),
		Labels: []string{cfg.Governor.Labels.ReadyForReviewLabelOrDefault()},
	})
	if err != nil && !errors.Is(err, forge.ErrLabelsNotApplied) {
		fail(err.Error())
		if isPermanentForgeRefusal(err) {
			r.settle(path, ".rejected", false)
			return
		}
		r.settle(path, "", true)
		r.logger.Warn("forge request relay: PR open failed, will retry", "repo", req.Repo, "head", req.Head, "error", err.Error())
		return
	}
	// A reused change request may be a person's, so only a new one is recorded.
	if !ref.AlreadyExisted {
		if err := recordForgeOpened(r.openedPath, forgeOpenedKey(cfg, req.Repo, ref.Number, req.Head)); err != nil {
			r.logger.Warn("forge request relay: could not record the opened change request; lanes cannot stack on it", "repo", req.Repo, "number", ref.Number, "error", err.Error())
		}
	}
	resp := github.PRResponse{OK: true, Number: ref.Number, URL: ref.URL, AlreadyExisted: ref.AlreadyExisted, At: r.stamp()}
	if err != nil {
		// Opened, but not held: say so, and never report it as a clean open.
		resp.Error = err.Error()
		r.logger.Error("forge request relay: PR opened without its review gate label", "repo", req.Repo, "number", ref.Number, "error", err.Error())
	}
	writeRelayResult(path, resp)
	r.settle(path, "", false)
	r.logger.Info("forge request relay: PR opened", "agent", req.Agent, "repo", req.Repo, "number", ref.Number, "already_existed", ref.AlreadyExisted)
}

// reservedLabels returns the labels in labels an agent may not set or clear
// through the relay: the hive's hold and gate labels and every label the
// GitHub label relay reserves (github.ReservedLabelForAgents).
func reservedLabels(cfg *config.Config, labels []string) []string {
	extra := holdLabelsForConfig(cfg)
	autoMerge := normalizedAutoMergeLabel(cfg.Governor.Labels.AutoMerge)
	var out []string
	for _, l := range labels {
		if github.HasHoldLabelWith([]string{l}, extra) || github.ReservedLabelForAgents(l, autoMerge) {
			out = append(out, l)
		}
	}
	return out
}

// forgeStatusPrefix precedes the HTTP status in the adapters' error text.
const forgeStatusPrefix = "returned status "

// isPermanentForgeRefusal reports whether err is a forge 4xx that no retry
// can fix (the forge rejected the request itself). 408 and 429 are
// throttling and stay transient.
func isPermanentForgeRefusal(err error) bool {
	// The forge took the call but left a label off, after the adapter
	// looked the label up and tried to create it: a retry sends the same
	// call (#19910).
	if errors.Is(err, forge.ErrLabelsMissing) {
		return true
	}
	// An approval label refused for an open change request (#20067) stays
	// refused until the reviewer acts; a failed review read is retried.
	if errors.Is(err, reviewgate.ErrChangesRequested) && !errors.Is(err, reviewgate.ErrUnreadable) {
		return true
	}
	msg := err.Error()
	i := strings.Index(msg, forgeStatusPrefix+"4")
	if i < 0 {
		return false
	}
	code := msg[i+len(forgeStatusPrefix) : min(len(msg), i+len(forgeStatusPrefix)+3)]
	return code != "408" && code != "429"
}

func (r *forgeRequestRelay) handleIssue(ctx context.Context, path string) {
	var req github.IssueRequest
	fail := func(msg string) { writeRelayResult(path, github.IssueResponse{OK: false, Error: msg, At: r.stamp()}) }
	if !r.readRequest(path, &req, fail) {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "issue"
	}
	cfg := r.cfg()

	var shape string
	switch kind {
	case "issue":
		if strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.Title) == "" {
			shape = "issue request requires repo and title"
		} else if reason := issueshape.ReportError(req.Title, req.Body); reason != "" {
			shape = reason
		} else if bad := reservedLabels(cfg, req.Labels); len(bad) > 0 {
			shape = "issue request names hive-controlled label(s) " + strings.Join(bad, ", ") + "; an agent may not set them"
		}
	case "comment":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Body) == "" {
			shape = "comment request requires repo, number, and body"
		} else if reason := github.CommentFileReferenceError(req.Body); reason != "" {
			shape = reason
		}
	case "label":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || len(req.Labels)+len(req.RemoveLabels) == 0 {
			shape = "label request requires repo, number, and at least one label"
		} else if bad := reservedLabels(cfg, append(append([]string{}, req.Labels...), req.RemoveLabels...)); len(bad) > 0 {
			shape = "label request names hive-controlled label(s) " + strings.Join(bad, ", ") + "; an agent may not add or remove them"
		}
	default:
		fail(fmt.Sprintf("%q requests are not supported on %s yet", kind, cfg.ForgeKindForRepo(req.Repo)))
		r.settle(path, ".rejected", false)
		return
	}
	if shape != "" {
		fail(shape)
		r.settle(path, ".bad", false)
		r.logger.Warn("forge request relay: malformed issue request quarantined", "agent", req.Agent, "repo", req.Repo, "kind", kind, "reason", shape)
		return
	}
	if r.issueAuthz == nil {
		fail("authorization denied: no authorizer configured (fail closed)")
		r.settle(path, ".denied", false)
		return
	}
	if err := r.issueAuthz(req.Agent, github.RequestFileOwnerUID(path), kind); err != nil {
		fail("authorization denied: " + err.Error())
		r.settle(path, ".denied", false)
		r.logger.Warn("forge request relay: issue request DENIED (policy)", "agent", req.Agent, "kind", kind, "repo", req.Repo, "reason", err.Error())
		return
	}
	if reason := repoRefusal(cfg, req.Agent, req.Repo); reason != "" {
		fail("repo rejected: " + reason)
		r.settle(path, ".rejected", false)
		return
	}
	w, err := forgeRelayWriterForRepo(cfg, req.Repo)
	if err != nil {
		fail("forge unavailable: " + err.Error())
		r.settle(path, ".rejected", false)
		return
	}

	resp := github.IssueResponse{OK: true, Number: req.Number, At: r.stamp()}
	switch kind {
	case "issue":
		labels := append(append([]string{}, req.Labels...), config.OriginLabelForAgent(req.Agent))
		var ref forge.IssueRef
		ref, err = w.CreateIssue(ctx, req.Repo, prosefilter.SanitizeTitle(req.Title), github.NeutralizeSlashCommands(prosefilter.StripAgentAttribution(prosefilter.Sanitize(req.Body))), labels) // writeback:solicited the agent's own issue request
		if err == nil || errors.Is(err, forge.ErrLabelsNotApplied) {
			resp.Number, resp.URL = ref.Number, ref.URL
			if err != nil {
				resp.Error, err = err.Error(), nil
			}
		}
	case "comment":
		err = w.CreateIssueComment(ctx, req.Repo, req.Number, github.NeutralizeSlashCommands(prosefilter.StripAgentAttribution(prosefilter.Sanitize(req.Body)))) // writeback:solicited the agent's own comment request
	case "label":
		if err = w.AddLabels(ctx, req.Repo, req.Number, req.Labels); err == nil { // writeback:solicited the agent's own label request
			for _, l := range req.RemoveLabels {
				if err = w.RemoveLabel(ctx, req.Repo, req.Number, l); err != nil { // writeback:solicited the agent's own label request
					break
				}
			}
		}
	}
	if err != nil {
		fail(err.Error())
		if isPermanentForgeRefusal(err) {
			r.settle(path, ".rejected", false)
			return
		}
		r.settle(path, "", true)
		r.logger.Warn("forge request relay: issue request failed, will retry", "kind", kind, "repo", req.Repo, "error", err.Error())
		return
	}
	writeRelayResult(path, resp)
	r.settle(path, "", false)
	r.logger.Info("forge request relay: issue request done", "agent", req.Agent, "kind", kind, "repo", req.Repo, "number", resp.Number)
}
