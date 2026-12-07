package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/claims"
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
//   - Issue kinds served: issue, comment, label, claim, close and edit_pr
//     (hivecommons/hive#22074). No request may add or remove a
//     hive-controlled label (the hold labels and
//     github.ReservedLabelForAgents). claim applies the claim-target gates
//     that need no GitHub data (the label policy of
//     github.IssueAssignLabelGate, the closed and pull-request states, the
//     filed-for-help marker and the claimed-by label conflict); close applies
//     the reporter-confirmation gate over a forge issue read, asking the
//     reporter once as on GitHub; edit_pr serves only a change request this
//     relay itself opened (forge_relay_opened.go is the proof of hive
//     authorship) and only while it is open. The GitHub-only halves of those
//     gates (the atomic claim ledger, the in-progress stage fact, stale
//     verified-close labels) are not reproduced; the issue read the gates
//     need comes from the forge adapter, and a repo whose adapter cannot
//     read one is refused. Other kinds are rejected with a reason so the
//     agent does not wait on them.
//   - A forge 4xx (other than 408 and 429) is final; other failures are
//     retried a bounded number of times.
//   - Push-branch requests are served, and merge requests are served through
//     the repo's forge.Merger with the GitHub merge relay's admission
//     (forge_push_relay.go, #19916, #22074). record_verdict and the review
//     events that post to the forge (approve, request changes, comment and
//     thread replies) are served with the GitHub review watcher's admission
//     checks (forge_review_relay.go, #20292, #22074), from reviewDir and from
//     sandbox review spools (#20308).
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

	// The merge queue's admission and forge router (#22074): the manager's
	// merge authorizer bound to the target (bindMergeAuthz), and the
	// per-repo forge.Merger selector (forgeMergeSelector). Without either,
	// every merge request is denied or rejected (fail closed).
	mergeAuthz github.MergeRequestAuthorizer
	mergeFor   github.ForgeMergeSelector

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
		r.logger.Debug("forge request relay started; idle unless every repo is off GitHub", "pr_dir", r.prDir, "issue_dir", r.issueDir)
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
// It does nothing unless every repo is off GitHub, read on each scan, so a
// reload that puts a repo on GitHub hands the queues back to the GitHub
// relays instead of this relay refusing their requests.
func (r *forgeRequestRelay) scanOnce(ctx context.Context) {
	if cfg := r.cfg(); cfg == nil || !cfg.AllReposOffGitHub() {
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
		r.handleMergeRequest(ctx, path)
	}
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
	// The agent_pr_created audit entry, so the review author rule can tell
	// which lane opened a change request through this relay
	// (auditAuthorAgentForPR, #22074), exactly as the GitHub PR relay's entry
	// does.
	if r.pushAudit != nil {
		r.pushAudit(github.AgentPRCreatedAuditRecord(req.Agent, req.Repo, ref.Number, ref.URL, ref.AlreadyExisted))
	}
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
	case "claim", "close":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Agent) == "" {
			shape = kind + " request requires repo, number, and agent"
		} else if kind == "claim" {
			// A claim writes only the relay's own claimed-by label; any label
			// the request itself names is refused the same way a label
			// request's would be, so a claim cannot smuggle a gate label in.
			if bad := reservedLabels(cfg, append(append([]string{}, req.Labels...), req.RemoveLabels...)); len(bad) > 0 {
				shape = "claim request names hive-controlled label(s) " + strings.Join(bad, ", ") + "; a claim may not add or remove them"
			}
		}
	case "edit_pr":
		shape = forgeEditPRShapeError(req)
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
	// The lane write allowlist (write_surface.allowlist) applies to the kinds
	// the GitHub issue relay gates with it too (#9587, #22074).
	if op := forgeIssueKindWriteOp(kind); op != "" && !cfg.AgentMayWrite(req.Agent, op) {
		fail("authorization denied: " + github.WriteAllowlistReason(req.Agent, op))
		r.settle(path, ".denied", false)
		r.logger.Warn("forge request relay: issue request DENIED (allowlist)", "agent", req.Agent, "kind", kind, "repo", req.Repo, "op", op)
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
	case "claim":
		// The claim-target gates that need no GitHub data, over one forge
		// issue read (#22074): the label policy of IssueAssignLabelGate, the
		// closed and pull-request states, the filed-for-help marker, and a
		// claimed-by label another lane or a person holds. The atomic ledger
		// the GitHub claim runs through is not reproduced; this relay is the
		// only writer of claimed-by labels on a forge-only hive, and its scan
		// is single-threaded, so the read-then-write here is the serial
		// equivalent.
		label := claims.ClaimedByLabel(claims.Claim{Holder: claims.ReplicaBase(req.Agent), Kind: claims.KindAgent})
		_, view, rerr := r.forgeIssueView(ctx, cfg, req.Repo, req.Number)
		if rerr != nil {
			err = rerr
			break
		}
		if reason := forgeClaimRefusal(cfg, req.Agent, label, view); reason != "" {
			fail("issue claim refused: " + reason)
			r.settle(path, ".denied", false)
			r.logger.Warn("forge request relay: claim refused (policy)", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "reason", reason)
			return
		}
		err = w.AddLabels(ctx, req.Repo, req.Number, []string{label}) // writeback:solicited the agent's own claim request
		if err == nil && r.pushAudit != nil {
			r.pushAudit(github.IssueClaimedAuditRecord(req.Agent, req.Repo, req.Number))
		}
	case "close":
		// The reporter-confirmation gate over one forge issue read (#22074):
		// a human-filed bug that opted into reporter confirmation is not
		// closed until the reporter confirms, unless the request records an
		// explicit maintainer override. The hive asks once, as on GitHub.
		api, view, rerr := r.forgeIssueView(ctx, cfg, req.Repo, req.Number)
		if rerr != nil {
			err = rerr
			break
		}
		reason := github.ReporterConfirmationCloseGateReasonFor(view.Labels, view.Body, view.Author,
			forgeAuthorIsHive(cfg, view.Author), cfg.Issues.ReporterConfirmationEnabled())
		if reason != "" && strings.TrimSpace(req.OverrideReason) == "" {
			if aerr := r.askReporterOnce(ctx, w, api, req, view); aerr != nil {
				err = aerr
				break
			}
			fail("close refused: " + reason)
			r.settle(path, ".denied", false)
			r.logger.Warn("forge request relay: close refused (reporter confirmation)", "agent", req.Agent, "repo", req.Repo, "number", req.Number)
			return
		}
		if reason != "" {
			// The override is recorded on the item, as on GitHub, so the
			// deliberate close leaves its reason behind.
			if cerr := w.CreateIssueComment(ctx, req.Repo, req.Number, fmt.Sprintf("Reporter-confirmation close override used for this human-filed bug-family issue.\n\nReason: %s", strings.TrimSpace(req.OverrideReason))); cerr != nil { // writeback:solicited the agent's own close request
				err = cerr
				break
			}
		}
		closer, ok := w.(forge.IssueCloser)
		if !ok {
			fail(fmt.Sprintf("close unavailable: the %s adapter cannot close issues", cfg.ForgeKindForRepo(req.Repo)))
			r.settle(path, ".rejected", false)
			return
		}
		err = closer.CloseIssue(ctx, req.Repo, req.Number) // writeback:solicited the agent's own close request
		if err == nil && r.pushAudit != nil {
			r.pushAudit(github.IssueClosedAuditRecord(req.Agent, req.Repo, req.Number, view.IsPull))
		}
	case "edit_pr":
		// The authorship gate (#22074): only a change request this relay
		// itself opened (its own record, forge_relay_opened.go), and only
		// while it is open. A merged or closed change request's description
		// is the record of what landed.
		openedByHive, oerr := forgeOpenedChangeRequestByNumber(r.openedPath, forgeOpenedKey(cfg, req.Repo, req.Number, ""))
		if oerr != nil {
			err = fmt.Errorf("reading the hive's change request record: %w", oerr)
			break
		}
		if !openedByHive {
			fail(fmt.Sprintf("edit_pr refused: %s#%d was not opened by this hive's relay, so its title and body are not the hive's to edit; leave a comment instead", req.Repo, req.Number))
			r.settle(path, ".rejected", false)
			r.logger.Warn("forge request relay: edit_pr refused (authorship)", "agent", req.Agent, "repo", req.Repo, "number", req.Number)
			return
		}
		crs, lerr := forgeRepoOpenChangeRequests(ctx, cfg, req.Repo)
		if lerr != nil {
			err = lerr
			break
		}
		open := false
		for _, cr := range crs {
			if cr.Number == req.Number {
				open = true
				break
			}
		}
		if !open {
			fail(fmt.Sprintf("edit_pr refused: %s#%d is closed or merged; its description is the record of what landed. Leave a comment instead", req.Repo, req.Number))
			r.settle(path, ".rejected", false)
			return
		}
		editor, ok := w.(forge.ChangeRequestEditor)
		if !ok {
			fail(fmt.Sprintf("edit_pr unavailable: the %s adapter cannot edit change requests", cfg.ForgeKindForRepo(req.Repo)))
			r.settle(path, ".rejected", false)
			return
		}
		var titlePtr, bodyPtr *string
		if title := strings.TrimSpace(req.Title); title != "" {
			title = prosefilter.SanitizeTitle(title)
			titlePtr = &title
			resp.Edited = append(resp.Edited, "title")
		}
		if strings.TrimSpace(req.Body) != "" {
			body := github.NeutralizeSlashCommands(prosefilter.StripAgentAttribution(prosefilter.Sanitize(req.Body)))
			bodyPtr = &body
			resp.Edited = append(resp.Edited, "body")
		}
		err = editor.EditChangeRequest(ctx, req.Repo, req.Number, titlePtr, bodyPtr) // writeback:solicited the agent's own edit_pr request, hive-opened change request only
		if err == nil && r.pushAudit != nil {
			sha := ""
			if bodyPtr != nil {
				sha = github.EditPRBodyDigest(*bodyPtr)
			}
			r.pushAudit(github.AgentPREditedAuditRecord(req.Agent, req.Repo, req.Number, resp.Edited, sha))
		}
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

// forgeIssueKindWriteOp maps an issue-request kind to its write-surface
// operation for the kinds the GitHub issue relay gates with the lane
// allowlist (#9587, #22074). The kinds served here before the allowlist
// existed (issue, comment, label) keep their behaviour and return "".
func forgeIssueKindWriteOp(kind string) string {
	switch kind {
	case "claim":
		return github.WriteOpClaim
	case "close":
		return github.WriteOpCloseIssue
	case "edit_pr":
		return github.WriteOpEditPR
	}
	return ""
}

// forgeEditPRShapeError is the GitHub issue relay's edit_pr shape check
// (issue_request_edit_pr.go), over the exported issueshape helpers: a
// hopeless request is refused before authorization and never retried.
func forgeEditPRShapeError(req github.IssueRequest) string {
	if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Agent) == "" {
		return "edit_pr request requires repo, number, and agent"
	}
	if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "" {
		return "edit_pr request requires a title or a body (an empty body cannot be written through the relay)"
	}
	for _, field := range []struct{ name, text string }{{"title", req.Title}, {"body", req.Body}} {
		if placeholder, ok := issueshape.UnsubstitutedTemplatePlaceholder(field.text); ok {
			return "edit_pr request " + field.name + " contains unsubstituted template placeholder " + strconv.Quote(placeholder)
		}
	}
	if strings.Contains(req.Title, "\n") {
		return "edit_pr request title must be a single line"
	}
	if issueshape.BodyHasMisEscapedNewlines(req.Body) {
		return "edit_pr request body contains literal newline escape sequences; use real newlines or --body-file"
	}
	return ""
}

// forgeIssueView reads one issue (or the issue side of a change request)
// through the repo's forge read adapter, for the claim and close gates. It
// fails closed: an adapter that cannot read an issue refuses the request
// rather than letting a gate run on no data, and a read that answers another
// number than the one asked for is an error, not evidence.
func (r *forgeRequestRelay) forgeIssueView(ctx context.Context, cfg *config.Config, repo string, number int) (forge.ReadAPI, forge.IssueView, error) {
	api, err := forgeReadAPIForRepo(cfg, repo)
	if err != nil {
		return nil, forge.IssueView{}, err
	}
	view, err := api.IssueView(ctx, repo, number)
	if err != nil {
		return nil, forge.IssueView{}, err
	}
	if view.Number != number {
		return nil, forge.IssueView{}, fmt.Errorf("the forge answered issue %d for %s#%d", view.Number, repo, number)
	}
	return api, view, nil
}

// forgeClaimRefusal is the claim-target gate over one forge issue read
// (#22074): the label policy of github.IssueAssignLabelGate (needs-human, the
// hold family, blocked, parked, never-claim), the pull-request and closed
// states, the filed-for-help marker naming the requesting lane, and a
// claimed-by label another lane or a person holds.
func forgeClaimRefusal(cfg *config.Config, agent, ownLabel string, view forge.IssueView) string {
	if view.IsPull {
		return github.ClaimBlockReasonPullRequest
	}
	if !strings.EqualFold(strings.TrimSpace(view.State), "open") {
		return github.ClaimBlockReasonIssueClosed
	}
	gate := github.IssueAssignLabelGate(view.Labels, view.Body, holdLabelsForConfig(cfg), cfg.Governor.Claims.EffectiveNeverClaimLabels(), cfg.Project.IssueFilter.NeedsDecisionLabel())
	if gate.Reason != "" {
		return gate.Reason
	}
	if filedBy := github.ParseFiledForHelpMarker(view.Body); filedBy != "" && strings.EqualFold(claims.ReplicaBase(filedBy), claims.ReplicaBase(agent)) {
		return github.ClaimBlockReasonFiledForHelpPrefix + filedBy + "; it was filed without --claim, so it is open for others - leave it to them unless a maintainer removes the filed-for-help marker"
	}
	for _, l := range view.Labels {
		if !claims.IsClaimedByLabel(l) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(l), ownLabel) {
			// The requesting lane's own claim: applying it again is the
			// idempotent re-claim the GitHub path allows a replica.
			continue
		}
		holder := claims.ClaimedByLabelLogin(l)
		if strings.EqualFold(strings.TrimSpace(l), claims.ClaimedByHumanLabel) {
			return claims.HumanClaimReason("human claim label", holder)
		}
		if holder == "" {
			holder = "another worker"
		}
		return "issue is already claimed by " + holder + "; back off and pick other work"
	}
	return ""
}

// forgeAuthorIsHive reports whether login is one of the hive's own forge
// identities: the configured forge user (project.ai_author or the effective
// author), the forgejo.login binding, the GitHub App bot login, or a lane's
// commit identity. It stands in for GitHub's "the author is a Bot" signal in
// the reporter-confirmation gate.
func forgeAuthorIsHive(cfg *config.Config, login string) bool {
	login = strings.TrimSpace(login)
	if login == "" {
		return false
	}
	ids := forgeHiveCommitIdentities(cfg)
	if cfg.Forgejo.Login != "" {
		ids.Logins = append(ids.Logins, cfg.Forgejo.Login)
	}
	return slices.ContainsFunc(ids.Logins, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), login) })
}

// askReporterOnce posts the reporter-confirmation request the close gate
// leaves behind when it refuses a close, once: an earlier ask is recognised
// by its marker in the item's comments and is not repeated. A failed comment
// listing fails open, as on GitHub - a duplicate ask is a smaller harm than
// closing with no explanation - and the label is ensured either way.
func (r *forgeRequestRelay) askReporterOnce(ctx context.Context, w forgeRelayWriter, api forge.ReadAPI, req github.IssueRequest, view forge.IssueView) error {
	asked := false
	if comments, cerr := api.IssueComments(ctx, req.Repo, req.Number); cerr == nil {
		for _, c := range comments {
			if strings.Contains(c.Body, github.ReporterConfirmationRequestMarker()) {
				asked = true
				break
			}
		}
	} else {
		r.logger.Warn("forge request relay: could not read the comments before asking the reporter; asking anyway",
			"repo", req.Repo, "number", req.Number, "error", cerr.Error())
	}
	if !asked {
		if cerr := w.CreateIssueComment(ctx, req.Repo, req.Number, github.ReporterConfirmationRequestCommentFor(view.Author)); cerr != nil { // writeback:solicited the agent's own close request
			return fmt.Errorf("posting the reporter-confirmation request: %w", cerr)
		}
	}
	if lerr := w.AddLabels(ctx, req.Repo, req.Number, []string{github.NeedsReporterConfirmationLabel()}); lerr != nil { // writeback:solicited the agent's own close request
		return fmt.Errorf("labeling the reporter-confirmation request: %w", lerr)
	}
	return nil
}
