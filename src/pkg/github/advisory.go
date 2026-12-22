package github

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/issueshape"
)

const (
	advisoryTitle     = "🐝 Hive Advisory Report"
	advisoryLabelName = "hive/advisory"
	advisoryLabelDesc = "Pinned advisory report from Hive agents"
	advisoryLabelClr  = "0e8a16"
)

// isAdvisoryTitle reports whether title is the advisory issue's, with the
// leading `[governor]` tag ignored: an advisory issue filed before titles
// carried the filer is the same standing issue as one filed after, so a
// hive upgrade never opens a second advisory per repo.
func isAdvisoryTitle(title string) bool {
	return issueshape.SameTitle(title, advisoryTitle)
}

// IssuesDisabledError reports that the advisory issue cannot be created or
// resolved because the target repo has its Issues feature turned off
// (has_issues=false). GitHub disables Issues on forks by default, so this is
// the common failure mode when a hive is pointed at a fork (#4329). It is a
// distinct class from the 403 "Resource not accessible by integration"
// App-permission failure: no amount of App reconfiguration fixes it, only a
// repo-settings change (or repointing the hive) does, so the message names
// that remedy.
type IssuesDisabledError struct {
	// Repo is the owner/name of the repo with Issues disabled.
	Repo string
	// Fork records whether the repo is a GitHub fork, the usual reason
	// Issues are off.
	Fork bool
}

func (e *IssuesDisabledError) Error() string {
	why := "common on forks"
	if e.Fork {
		why = "it is a fork, and GitHub disables Issues on forks by default"
	}
	return fmt.Sprintf("Issues are disabled on %s (%s) — enable Issues in the repo's Settings > General > Features, or point the hive at the upstream repo", e.Repo, why)
}

// ProbeIssuesDisabled reads owner/repo's metadata and reports whether its
// Issues feature is off. It returns a non-nil *IssuesDisabledError when
// has_issues=false, (nil, nil) when Issues are on, and the lookup error when
// the metadata probe itself failed — callers decide whether that fails open.
// Shared by the advisory create path (#4329) and the dashboard's proactive
// watched-repo check (#9972) so both name the same cause and remedy.
func (c *Client) ProbeIssuesDisabled(ctx context.Context, owner, repo string) (*IssuesDisabledError, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	ghRepo, _, err := c.client.Repositories.Get(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	return IssuesDisabledFor(owner, repo, ghRepo), nil
}

// IssuesDisabledFor classifies metadata already read for owner/repo the way
// ProbeIssuesDisabled does: a non-nil *IssuesDisabledError when has_issues is
// false, nil otherwise (including nil metadata).
func IssuesDisabledFor(owner, repo string, meta *gh.Repository) *IssuesDisabledError {
	if meta != nil && !meta.GetHasIssues() {
		return &IssuesDisabledError{Repo: owner + "/" + repo, Fork: meta.GetFork()}
	}
	return nil
}

// writeForbiddenMessage is GitHub's 403 body when an installation token may
// not act on the resource: the comment was authored by another identity, or
// the repository is outside this installation's scope. Mirrors
// githubWriteForbiddenText in cmd/hive, which classifies the same text.
const writeForbiddenMessage = "Resource not accessible by integration"

// RepoMovedError reports that a repository the hive is configured for has been
// transferred to a different owner (#11791). GitHub follows the rename
// redirect for every READ, so the hive keeps finding the advisory issue and
// its digest comment — but an installation token is bound to the ORIGINAL
// owner's installation, and GitHub refuses every write under the new owner
// with 403 "Resource not accessible by integration". No change to the old
// installation can fix it; the remedy is to install the App on the new owner
// (if it is not already) and repoint the hive.
type RepoMovedError struct {
	// Configured is the owner/name the hive is pointed at.
	Configured string
	// Current is the owner/name GitHub now reports for the same repository.
	Current string
}

func (e *RepoMovedError) Error() string {
	newOwner := e.Current
	if i := strings.Index(newOwner, "/"); i > 0 {
		newOwner = newOwner[:i]
	}
	return fmt.Sprintf("%s has been transferred to %s — the hive App's installation on the old owner can read it "+
		"(GitHub follows the redirect) but every write returns 403 (%s). Install the hive App on '%s' if it is not "+
		"already, then update this hive's configured repo to %s; nothing under the old owner can be changed to fix this",
		e.Configured, e.Current, writeForbiddenMessage, newOwner, e.Current)
}

// ProbeRepoMoved reads owner/repo's metadata and reports whether GitHub now
// serves it under a different full name — the deterministic signature of an
// org transfer or rename. It returns a non-nil *RepoMovedError when the
// canonical full_name differs (case-insensitively) from owner/repo, (nil, nil)
// when it matches, and the lookup error when the probe itself failed.
func (c *Client) ProbeRepoMoved(ctx context.Context, owner, repo string) (*RepoMovedError, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	ghRepo, _, err := c.client.Repositories.Get(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	configured := owner + "/" + repo
	current := ghRepo.GetFullName()
	if current == "" || strings.EqualFold(current, configured) {
		return nil, nil
	}
	return &RepoMovedError{Configured: configured, Current: current}, nil
}

// isWriteForbiddenError reports whether err is GitHub's 403 "Resource not
// accessible by integration". The structured status is preferred; the text
// match covers errors that were wrapped into plain strings upstream.
func isWriteForbiddenError(err error) bool {
	if err == nil {
		return false
	}
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		return ghErr.Response.StatusCode == http.StatusForbidden &&
			strings.Contains(ghErr.Message, writeForbiddenMessage)
	}
	text := err.Error()
	return strings.Contains(text, "403") && strings.Contains(text, writeForbiddenMessage)
}

// isDigestEditUnrecoverable reports whether a failed PATCH of an existing
// digest comment can never succeed on retry: GitHub refused this identity
// (403 write-forbidden) or the comment is gone (404). Anything else — rate
// limit, 5xx, network — is transient and is left to the next cycle's retry.
func isDigestEditUnrecoverable(err error) bool {
	if isWriteForbiddenError(err) {
		return true
	}
	var ghErr *gh.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound
}

// classifyDigestWriteError enriches a failed digest CREATE. A write-forbidden
// 403 is probed for the one cause the installation cannot see about itself —
// the repository has moved owners (#11791) — and, when confirmed, wrapped in a
// *RepoMovedError so the hub health row and dashboard banner name the real
// remedy instead of "tick the repo in the installation". The probe is a single
// READ and runs only on the already-failed path, so it costs nothing on a
// healthy cycle; a failed probe returns the original error unchanged.
func (c *Client) classifyDigestWriteError(ctx context.Context, owner, repo string, err error) error {
	if !isWriteForbiddenError(err) {
		return err
	}
	moved, probeErr := c.ProbeRepoMoved(ctx, owner, repo)
	if probeErr != nil {
		c.logger.Debug("could not probe repo transfer after write-forbidden digest post",
			slog.String("repo", owner+"/"+repo), slog.String("error", probeErr.Error()))
		return err
	}
	if moved == nil {
		return err
	}
	return fmt.Errorf("%w: %w", moved, err)
}

// EnsureAdvisoryIssue finds or creates the pinned advisory issue for a repo.
// Returns the issue number.
func (c *Client) EnsureAdvisoryIssue(ctx context.Context, repo string) (int, error) {
	if c == nil {
		return 0, ErrNoGitHubClient
	}
	owner := c.org
	if parts := strings.SplitN(repo, "/", 2); len(parts) == 2 {
		owner = parts[0]
		repo = parts[1]
	}

	num, err := c.findAdvisoryIssue(ctx, owner, repo)
	if err != nil {
		return 0, fmt.Errorf("searching for advisory issue: %w", err)
	}
	if num > 0 {
		c.logger.Info("found existing advisory issue", slog.String("repo", repo), slog.Int("number", num))
		return num, nil
	}
	return c.createAdvisoryIssue(ctx, owner, repo, primaryAdvisoryIssueBody)
}

// primaryAdvisoryIssueBody is the body of the primary repo's advisory report.
const primaryAdvisoryIssueBody = "This issue collects advisory findings from Hive agents.\n\n" +
	"At lower ACMM levels, some agents work in advisory mode — they analyze code and post findings " +
	"here but do not create issues or PRs. At higher levels, designated agents (e.g. quality) can " +
	"open issues and PRs directly, while other agents remain advisory-only.\n\n" +
	"The governor posts periodic digest comments summarizing what advisory agents found.\n\n" +
	"**Do not close this issue.** It is a living document."

// createAdvisoryIssue files a new advisory report in owner/repo with body,
// after checking the repo can hold issues at all. Callers have already
// searched for an existing report and found none.
func (c *Client) createAdvisoryIssue(ctx context.Context, owner, repo, body string) (int, error) {
	// Before attempting to create, check whether the repo can hold issues at
	// all. A fork (or any repo with the Issues feature off) has no Issues tab:
	// the create below would fail with a 410 that reads like an auth problem,
	// and the fleet alert would blame the App. Name the real cause instead
	// (#4329). A failed metadata probe fails OPEN — the create attempt then
	// produces its own, real error.
	if disabled, repoErr := c.ProbeIssuesDisabled(ctx, owner, repo); repoErr == nil {
		if disabled != nil {
			return 0, disabled
		}
	} else {
		c.logger.Warn("could not check repo has_issues before advisory issue create",
			slog.String("repo", repo), slog.String("error", repoErr.Error()))
	}

	c.logger.Info("creating advisory issue", slog.String("repo", repo))

	_, _, labelErr := c.client.Issues.CreateLabel(ctx, owner, repo, &gh.Label{
		Name:        gh.Ptr(advisoryLabelName),
		Description: gh.Ptr(advisoryLabelDesc),
		Color:       gh.Ptr(advisoryLabelClr),
	})
	labelExists := labelErr == nil || strings.Contains(labelErr.Error(), "already_exists")
	if !labelExists {
		c.logger.Warn("could not create advisory label, issue will be created without it", slog.String("error", labelErr.Error()))
	}

	if pc, ok := c.takeAdvisoryPersonClose(owner + "/" + repo); ok {
		body = advisoryReplacesNote(pc) + body
	}
	// Invocation-attribution trail (attribution.go): this issue is created by
	// the hive itself, so the "agent" is the governor flow — backend/model are
	// genuinely unknown here and are omitted rather than guessed. Trailer is
	// config-gated; the audit entry below is unconditional.
	meta := InvocationMeta{Agent: AttributionAgentGovernor}
	if c.attributionTrailerOn() {
		body = AppendTrailer(body, meta)
	}

	req := &gh.IssueRequest{
		Title: gh.Ptr(issueshape.AgentIssueTitle(config.OriginSourceGovernor, advisoryTitle)),
		Body:  gh.Ptr(body),
	}
	var labels []string
	if labelExists {
		labels = append(labels, advisoryLabelName)
	}
	// The governor files this on its own behalf: origin/governor is its
	// provenance label (hive/advisory stays the standing-issue signal).
	originLabel := config.OriginLabel(config.OriginSourceGovernor)
	if err := c.ensureOriginLabel(ctx, owner, repo, originLabel); err != nil {
		c.logger.Warn("could not ensure origin label, advisory issue will be created without it", slog.String("label", originLabel), slog.String("error", err.Error()))
	} else {
		labels = append(labels, originLabel)
	}
	if len(labels) > 0 {
		req.Labels = &labels
	}
	// Idempotency across concurrent callers (#11579): findAdvisoryIssue is a
	// search-then-create with no key, so two EnsureAdvisoryIssue callers
	// whose searches both came back empty both created. The claim serialises
	// them on one target per repo and journals the create, so the second
	// caller is a replay of the first inside issueCreateIdempotencyWindow.
	// Body and labels are not inputs: the attribution trailer varies and the
	// label may be missing, and neither changes which issue this is.
	var issue *gh.Issue
	claim := effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindIssueCreate,
		Target: effects.StableDigest("advisory", advisoryTitle),
		Inputs: map[string]string{
			"flow":   "advisory",
			"title":  effects.StableDigest(advisoryTitle),
			"window": issueCreateIdempotencyBucket(issueCreateNow()),
		},
	}
	res, found := c.priorBucketIssueCreate(ctx, claim)
	if !found {
		var err error
		res, err = effects.Execute(ctx, c.mutationBoundary(), claim, func(ctx context.Context) (effects.Result, error) {
			var apiErr error
			issue, _, apiErr = c.client.Issues.Create(ctx, owner, repo, req)
			if apiErr != nil {
				if isDefiniteIssueRefusal(apiErr) {
					return effects.Result{}, effects.NotApplied(apiErr)
				}
				return effects.Result{}, apiErr
			}
			return effects.Result{Provenance: issue.GetHTMLURL()}, nil
		})
		if err != nil {
			return 0, fmt.Errorf("creating advisory issue: %w", err)
		}
	}
	if issue == nil {
		number, parseErr := parseIssueNumberFromURL(res.Provenance)
		if parseErr != nil {
			return 0, fmt.Errorf("creating advisory issue: replayed as already applied but recorded provenance %q is not an issue URL: %w", res.Provenance, parseErr)
		}
		c.logger.Info("advisory issue create replayed as already applied, reusing the journaled issue",
			slog.String("repo", repo), slog.Int("number", number))
		c.rememberAdvisoryIssue(owner+"/"+repo, number)
		return number, nil
	}
	c.rememberAdvisoryIssue(owner+"/"+repo, issue.GetNumber())
	c.recordWriteAudit(AuditActionHiveIssueCreated, meta,
		WriteTarget{Repo: owner + "/" + repo, Number: issue.GetNumber()},
		"author", issue.GetUser().GetLogin(),
		"url", issue.GetHTMLURL(),
		"flow", "advisory")

	c.logger.Info("created advisory issue — pin it manually for visibility", slog.String("repo", repo), slog.Int("number", issue.GetNumber()))
	return issue.GetNumber(), nil
}

const (
	advisoryDigestPrefix    = "## 🐝 Advisory Digest"
	githubCommentCharLimit  = 65536
	truncationFooterPadding = 200
	// advisoryDigestMarker opens the HTML comment that anchors the one
	// upserted digest comment per issue (#17435): "<!-- hive:advisory-digest
	// updates=N -->". N is read back from the existing comment on every
	// cycle, so the counter continues across governor restarts without any
	// local store.
	advisoryDigestMarker = "<!-- hive:advisory-digest"
	// advisoryDigestWrapReserve is the room kept under githubCommentCharLimit
	// for the marker line and the "Updated N times" footer that wrap the
	// rendered digest.
	advisoryDigestWrapReserve = 256
	// advisoryDigestAuditInterval is how often (in digest posts) an
	// advisory_commented audit entry is emitted, in addition to the very first
	// post. The digest is refreshed ~once a minute; a value of 50 yields roughly
	// one audit pulse per ~50 minutes, enough to show the loop is alive without
	// flooding the dashboard audit log.
	advisoryDigestAuditInterval = 50
	// advisoryDigestWriteThroughInterval bounds how many consecutive
	// unchanged-digest cycles may be skipped before a real write is forced
	// (#4818). A skipped cycle proves a PRIOR successful write, not current
	// write permission, so without a periodic write-through a 403 regression
	// (App loses issues:write, repo dropped from the installation) would stay
	// invisible for as long as the digest stayed quiet. At ~one cycle a minute
	// this forces roughly one real write per hour — enough to keep the
	// App-banner logic honest while still eliminating ~98% of the no-op edits.
	advisoryDigestWriteThroughInterval = 60
	// advisoryDigestCommentsPerPage is the page size used when scanning a
	// target's comments for the bot's own digest. 100 is GitHub's maximum for
	// this endpoint; using anything smaller only multiplies the number of
	// round trips needed to cover the same history.
	advisoryDigestCommentsPerPage = 100
	// advisoryDigestScanMaxPages bounds that scan (#5522). findDigestComment
	// used to read ONE page of 50 and stop, so on any target carrying more
	// than ~50 comments the bot could not see its own digest and CREATEd a
	// fresh one every cycle instead of EDITing — each new comment pushing the
	// digest one position further out of reach. That is the mechanism that
	// turned a repeat-post bug into 250 separate comments on
	// ibm/alchemy-logging#686.
	//
	// The scan now walks pages NEWEST-FIRST (direction=desc), because the
	// bot's own digest is overwhelmingly likely to be recent: the common case
	// resolves on page 1 at the same one-call cost as before, and a target
	// with thousands of ancient comments is still covered near its head.
	//
	// 10 pages x 100 = the most recent 1,000 comments per cycle. WHEN THE CAP
	// IS HIT the scan stops and reports "not found" — the same answer it gives
	// for a genuinely absent digest, so the post path CREATEs a new digest
	// comment. That is a deliberate trade: a digest older than the 1,000 most
	// recent comments on a target is effectively unreachable, and one new
	// comment (which every later cycle then finds on page 1 and edits) is
	// preferable to walking unbounded history on every ~60s cycle. The cap
	// being hit is logged at Warn so the case is visible rather than silent.
	advisoryDigestScanMaxPages = 10
)

// PostAdvisoryDigest updates the existing digest comment on the advisory issue,
// or creates one if none exists. This prevents duplicate comments on each eval cycle.
func (c *Client) PostAdvisoryDigest(ctx context.Context, repo string, issueNum int, digest string) error {
	if c == nil {
		return ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)

	// Repo pause (#6203) means NO hive write against the repo, and the digest
	// is a write: an edit of the pinned comment, or a fresh comment when the
	// pinned one is out of reach. It is checked before the unchanged-skip
	// below so a paused repo never reaches the forge at all, and nothing
	// about the process-memory hash state is touched, so the first cycle
	// after the pause is lifted posts exactly as the first after boot does.
	if perr, paused := c.repoPausedError(repo); paused {
		c.logger.Info("advisory digest skipped: repo paused",
			slog.String("repo", repo), slog.Int("issue", issueNum),
			slog.String("by", perr.By), slog.String("reason", perr.Reason))
		c.recordWriteAudit(AuditActionAdvisoryDigestSuppressed, InvocationMeta{Agent: AttributionAgentGovernor},
			WriteTarget{Repo: owner + "/" + repoName, Number: issueNum},
			"reason", "repo-paused",
			"paused_by", perr.By,
			"pause_reason", perr.Reason,
			"flow", "advisory-digest")
		return perr
	}

	// Canary-gated like CreateIssue/CreatePR/CreateIssueComment
	// (kubestellar/hive#4960): the digest aggregates agent-sourced advisory
	// finding text, so it is a secondary exfiltration channel that must honor
	// the same fail-closed contract as the primary write paths.
	if leak, ok := c.scanCanaryText(digest, "hive-advisory-digest:"+repo); ok {
		if c.canaryFailClosed {
			return fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
		}
	}
	digest = truncateDigestTo(logscrub.ScrubString(digest), githubCommentCharLimit-advisoryDigestWrapReserve)

	// Skip-if-unchanged guard (#4818): the digest is re-rendered ~once a
	// minute, and at steady state the body is byte-identical cycle after
	// cycle — rewriting the pinned comment anyway burned ~1,440 no-op GitHub
	// writes/day. Hash the FINAL body (post-scrub, post-truncation — exactly
	// the bytes that would go over the wire) and skip the whole forge
	// round-trip when it matches the last body this process successfully
	// wrote. Returning nil is deliberate: an unchanged skip is a HEALTHY
	// cycle, so the caller's success path still advances the
	// advisory-staleness freshness record (RecordAdvisoryPost). Three cases
	// always write: the first post after process start (no hash yet), a
	// changed body, and the periodic write-through that re-proves write
	// permission (see advisoryDigestWriteThroughInterval).
	key := fmt.Sprintf("%s/%s#%d", owner, repoName, issueNum)
	digestHash := fmt.Sprintf("%x", sha256.Sum256([]byte(digest)))
	c.advisoryMu.Lock()
	if c.advisoryDigestSkips == nil {
		c.advisoryDigestSkips = make(map[string]int)
	}
	// writeThrough records that this cycle is the periodic re-proof of write
	// permission rather than a content update. The #5507 suppression below
	// must NOT swallow it: its whole purpose is to make a 403 regression
	// visible, and a suppressed cycle performs no write and so proves nothing.
	writeThrough := false
	if c.advisoryDigestHashes[key] == digestHash {
		if c.advisoryDigestSkips[key] < advisoryDigestWriteThroughInterval-1 {
			c.advisoryDigestSkips[key]++
			skips := c.advisoryDigestSkips[key]
			c.advisoryMu.Unlock()
			c.logger.Debug("advisory digest unchanged — skipping forge write",
				slog.String("repo", repo), slog.Int("issue", issueNum),
				slog.Int("consecutive_skips", skips))
			return nil
		}
		writeThrough = true
	}
	c.advisoryMu.Unlock()

	existing, err := c.findDigestCommentDetail(ctx, owner, repoName, issueNum)
	if err != nil {
		// A partial scan that already found an adoptable digest comment still
		// edits it — better than a duplicate. But a scan that failed before
		// anything usable turned up must NOT fall through to CREATE: the
		// unread pages may well hold this hive's own digest, and creating
		// blind is the duplicate-per-cycle mechanism of #5507/#5522 all over
		// again. This is the path a critical-reserve refusal takes (#26304):
		// the transport refuses the LIST read below github.api_critical, the
		// scan returns nothing, and the old fallback warned "creating new" on
		// every ~60s cycle until the budget reset — while the CREATE it
		// announced was itself refused, or, when the read alone failed,
		// duplicated the digest. Failing the cycle instead costs nothing: the
		// reset is typically seconds away and the next cycle re-runs the
		// scan. The error is wrapped with %w so the caller's rate-limit
		// classification (classifyAdvisoryPostError) still sees the refusal.
		if !existing.found() {
			return fmt.Errorf("searching for existing advisory digest comment on %s#%d: %w", repo, issueNum, err)
		}
		c.logger.Warn("advisory digest comment scan failed after finding the digest — editing it",
			slog.String("repo", repo), slog.Int("issue", issueNum),
			slog.Int("comment_id", existing.id), slog.String("error", err.Error()))
	}

	// Repeat suppression (#5507). The baseline is the digest ALREADY ON THE
	// TARGET, just fetched above — not process memory — so a governor that
	// restarts (the login-blocked spokes in the report restart often) reaches
	// the same decision instead of forgetting and resuming the spam. See
	// advisory_suppress.go for why the material fingerprint must exclude
	// timestamps, and for the zero-finding cap.
	//
	// Note this suppresses the EDIT of an existing digest comment as well as
	// the creation of a new one. Editing is cheap for subscribers (GitHub does
	// not re-notify on an edit), but the runaway in #5507 was CREATION: once a
	// target accumulates more than one page of comments, findDigestComment no
	// longer sees the bot's own digest and every cycle creates a fresh one.
	// Suppressing on material content stops that at the source regardless of
	// which branch the write would have taken.
	// The changed-content floor (#17435) measures from the later of the
	// target's updated_at and this process's own last write, so neither a
	// lagging comment list nor a restart lets a drifting digest through
	// inside governor.advisory.digest_min_interval.
	now := time.Now()
	c.advisoryMu.Lock()
	minInterval := c.advisoryDigestMinInterval
	postedAt := existing.updatedAt
	if last := c.advisoryDigestLastWrite[key]; last.After(postedAt) {
		postedAt = last
	}
	c.advisoryMu.Unlock()
	sup := evaluateDigestSuppression(digest, existing.body, existing.found(), postedAt, now, minInterval)
	if sup.suppress && writeThrough {
		c.logger.Debug("advisory digest suppression overridden by periodic write-through",
			slog.String("repo", repo), slog.Int("issue", issueNum),
			slog.String("reason", sup.reason))
		sup = digestSuppression{}
	}
	if sup.suppress {
		// A suppressed cycle counts toward the write-through streak exactly as
		// an #4818 unchanged-skip does. Without this the streak would never
		// advance past 0 — every cycle would be suppressed here BEFORE the
		// counter was touched — and the periodic permission re-proof would
		// stop firing forever, silently disabling the 403 regression probe.
		c.advisoryMu.Lock()
		c.advisoryDigestHashes = ensureStringMap(c.advisoryDigestHashes)
		c.advisoryDigestHashes[key] = digestHash
		c.advisoryDigestSkips[key]++
		c.advisoryMu.Unlock()

		// Audit-log only — deliberately NOT a comment on the issue, which
		// would swap one kind of subscriber noise for another.
		c.recordWriteAudit(AuditActionAdvisoryDigestSuppressed, InvocationMeta{Agent: AttributionAgentGovernor},
			WriteTarget{Repo: owner + "/" + repoName, Number: issueNum},
			"reason", sup.reason,
			"flow", "advisory-digest")
		c.logger.Info("advisory digest suppressed — not posting",
			slog.String("repo", repo), slog.Int("issue", issueNum),
			slog.String("reason", sup.reason))
		// nil, like the #4818 unchanged-skip: a suppressed cycle is a HEALTHY
		// cycle, so the caller's success path still advances the
		// advisory-staleness freshness record rather than alarming the hub.
		return nil
	}

	commentID := existing.id
	var author string
	updates := parseDigestUpdates(existing.body) + 1
	if commentID > 0 && !writeThrough {
		// Per-anchor unchanged guard (#16439). The listed body the #5507
		// suppression compares against can lag the last PATCH (the comment
		// list is eventually consistent), so at steady state the digest was
		// still re-edited with identical material content every cycle.
		// Compare the pending material fingerprint with the one this process
		// last WROTE to this exact anchor and skip the PATCH when they match;
		// the periodic write-through still forces a real write.
		anchorKey := fmt.Sprintf("%s@%d", key, commentID)
		pendingFP := materialDigestFingerprint(digest)
		c.advisoryMu.Lock()
		unchanged := c.advisoryDigestAnchorHashes[anchorKey] == pendingFP
		if unchanged {
			c.advisoryDigestHashes = ensureStringMap(c.advisoryDigestHashes)
			c.advisoryDigestHashes[key] = digestHash
			c.advisoryDigestSkips[key]++
		}
		c.advisoryMu.Unlock()
		if unchanged {
			c.logger.Debug("advisory digest material content unchanged for anchor — skipping edit",
				slog.String("repo", repo), slog.Int("issue", issueNum), slog.Int("comment_id", commentID))
			return nil
		}
	}
	action := "edit"
	if commentID > 0 {
		edited, _, err := c.client.Issues.EditComment(ctx, owner, repoName, int64(commentID), &gh.IssueComment{
			Body: gh.Ptr(wrapDigestComment(digest, updates, now)),
		})
		switch {
		case err == nil:
			author = edited.GetUser().GetLogin()
		case isDigestEditUnrecoverable(err):
			// The existing digest cannot be edited by THIS identity (403:
			// foreign-authored or outside this installation's scope) or no
			// longer exists (404). Retrying the PATCH every cycle can never
			// succeed, so fall through to a fresh comment under the hive's
			// own identity; every later cycle finds and edits THAT one
			// (#11791). If the CREATE is refused too, the failure is
			// classified below so the operator is told the real cause.
			c.logger.Warn("advisory digest comment cannot be edited by this identity — creating a new one",
				slog.String("repo", owner+"/"+repoName), slog.Int("issue", issueNum),
				slog.Int("comment_id", commentID), slog.String("error", err.Error()))
			commentID = 0
		default:
			return fmt.Errorf("updating advisory digest comment on %s#%d: %w", repo, issueNum, err)
		}
	}
	if commentID == 0 {
		action = "create"
		updates = 1
		comment, _, err := c.client.Issues.CreateComment(ctx, owner, repoName, issueNum, &gh.IssueComment{
			Body: gh.Ptr(wrapDigestComment(digest, updates, now)),
		})
		if err != nil {
			return fmt.Errorf("posting advisory digest to %s#%d: %w", repo, issueNum, c.classifyDigestWriteError(ctx, owner, repoName, err))
		}
		author = comment.GetUser().GetLogin()
		commentID = int(comment.GetID())
	}

	// Audit the FIRST post and every advisoryDigestAuditInterval-th one, not the
	// ~once-a-minute refreshes in between: auditing every update would flood the
	// audit log (1000s/day) and evict the discrete create→merge events. A
	// periodic pulse still proves the advisory loop is alive on the dashboard.
	c.advisoryMu.Lock()
	if c.advisoryDigestPosts == nil {
		c.advisoryDigestPosts = make(map[string]int)
	}
	if c.advisoryDigestHashes == nil {
		c.advisoryDigestHashes = make(map[string]string)
	}
	// Record the hash only after a SUCCESSFUL write (errors returned above),
	// so a failed edit keeps being retried every cycle rather than skipped as
	// "already posted". Reset the skip streak: the write-through clock starts
	// over from any real write.
	c.advisoryDigestHashes[key] = digestHash
	c.advisoryDigestSkips[key] = 0
	if c.advisoryDigestLastWrite == nil {
		c.advisoryDigestLastWrite = make(map[string]time.Time)
	}
	c.advisoryDigestLastWrite[key] = now
	if commentID > 0 {
		// Persist the anchor this write landed on and its material
		// fingerprint (#16439): the next cycle re-pins to it past any
		// foreign-authored digest comment and skips the PATCH when the
		// rendered content has not materially changed.
		if c.advisoryDigestAnchors == nil {
			c.advisoryDigestAnchors = make(map[string]int)
		}
		c.advisoryDigestAnchors[key] = commentID
		c.advisoryDigestAnchorHashes = ensureStringMap(c.advisoryDigestAnchorHashes)
		c.advisoryDigestAnchorHashes[fmt.Sprintf("%s@%d", key, commentID)] = materialDigestFingerprint(digest)
	}
	c.advisoryDigestPosts[key]++
	count := c.advisoryDigestPosts[key]
	c.advisoryMu.Unlock()

	// The caller logs "posted" for every healthy cycle, skipped or not; this
	// line marks the cycles that actually reached the forge (#17435).
	c.logger.Info("advisory digest comment written",
		slog.String("repo", repo), slog.Int("issue", issueNum),
		slog.Int("comment_id", commentID), slog.String("action", action),
		slog.Int("updates", updates), slog.Bool("write_through", writeThrough))

	if count == 1 || count%advisoryDigestAuditInterval == 0 {
		c.recordWriteAudit(AuditActionAdvisoryCommented, InvocationMeta{Agent: AttributionAgentGovernor},
			WriteTarget{Repo: owner + "/" + repoName, Number: issueNum},
			"author", author,
			"post_count", strconv.Itoa(count),
			"flow", "advisory-digest")
	}
	return nil
}

// ProbeIssueWrite (#2353) verifies that the current credential can actually
// WRITE to repo by performing a benign, self-reverting edit of the advisory
// issue: it reads the issue's current body and writes that same body straight
// back. GitHub records no visible change, but the request still exercises the
// exact issues:write path (and repo scope) a real digest post needs.
//
// This closes the recheck false-positive: a READ (finding the advisory issue)
// succeeds even when the App cannot write, and an installation-permission check
// cannot see that the repo is absent from the App installation's selected
// repos. Only a real write proves write capability, so callers that must not
// clear the write-forbidden banner (#2353) probe with this before declaring the
// App healthy.
//
// Returns nil on a successful write; the underlying error (e.g. the 403
// "Resource not accessible by integration") otherwise, so the caller can
// classify it exactly as it would a failed digest post.
func (c *Client) ProbeIssueWrite(ctx context.Context, repo string, issueNum int) error {
	if c == nil {
		return ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, repoName, issueNum)
	if err != nil {
		return fmt.Errorf("reading advisory issue %s#%d for write probe: %w", repo, issueNum, err)
	}
	// Write the current body back unchanged — a no-op edit that still requires
	// (and thus proves) issues:write on THIS repo.
	_, _, err = c.client.Issues.Edit(ctx, owner, repoName, issueNum, &gh.IssueRequest{
		Body: gh.Ptr(issue.GetBody()),
	})
	if err != nil {
		return fmt.Errorf("write probe on advisory issue %s#%d: %w", repo, issueNum, err)
	}
	return nil
}

func truncateDigest(digest string) string {
	return truncateDigestTo(digest, githubCommentCharLimit)
}

// truncateDigestTo cuts digest to fit within limit bytes (footer included),
// reporting GitHub's comment limit in the footer so the reader sees the real
// constraint rather than the wrapper's reserve.
func truncateDigestTo(digest string, limit int) string {
	if len(digest) <= limit {
		return digest
	}
	cutoff := limit - truncationFooterPadding
	lastNewline := strings.LastIndex(digest[:cutoff], "\n")
	if lastNewline > 0 {
		cutoff = lastNewline
	}
	// Ensure cutoff doesn't split a UTF-8 character
	for cutoff > 0 && !utf8.RuneStart(digest[cutoff]) {
		cutoff--
	}
	return digest[:cutoff] + fmt.Sprintf("\n\n---\n⚠️ *Digest truncated: %d → %d characters (GitHub limit: %d)*\n", len(digest), cutoff, githubCommentCharLimit)
}

// SetAdvisoryDigestMinInterval sets the floor between two writes of a changed
// digest to the same target (governor.advisory.digest_min_interval, #17435).
// The governor calls it every eval cycle from live config; 0 disables the
// gate. Nil-safe like PostAdvisoryDigest.
func (c *Client) SetAdvisoryDigestMinInterval(d time.Duration) {
	if c == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	c.advisoryMu.Lock()
	c.advisoryDigestMinInterval = d
	c.advisoryMu.Unlock()
}

// isAdvisoryDigestBody reports whether a comment body is a hive advisory
// digest: either the #17435 marker or the legacy bare heading, so digests
// written before the marker existed are still adopted and edited in place.
func isAdvisoryDigestBody(body string) bool {
	return strings.HasPrefix(body, advisoryDigestMarker) || strings.HasPrefix(body, advisoryDigestPrefix)
}

// digestUpdatesPattern reads the update counter out of the marker.
var digestUpdatesPattern = regexp.MustCompile(`<!-- hive:advisory-digest updates=(\d+) -->`)

// parseDigestUpdates returns how many times the existing digest comment has
// been written according to its marker; 0 for a legacy or absent comment.
func parseDigestUpdates(body string) int {
	m := digestUpdatesPattern.FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

// wrapDigestComment frames the rendered digest with the upsert marker and the
// "Updated N times · last <ts>" footer (#17435). Both are excluded from the
// material fingerprint (see volatileDigestPatterns), so the bookkeeping never
// makes an unchanged digest look changed.
func wrapDigestComment(digest string, updates int, now time.Time) string {
	times := "times"
	if updates == 1 {
		times = "time"
	}
	return fmt.Sprintf("%s updates=%d -->\n%s\n\n_Updated %d %s · last %s_\n",
		advisoryDigestMarker, updates, strings.TrimRight(digest, "\n"), updates, times, now.UTC().Format(time.RFC3339))
}

func (c *Client) ensureAdvisoryLabel(ctx context.Context, owner, repo string, issueNum int) {
	_, _, labelErr := c.client.Issues.CreateLabel(ctx, owner, repo, &gh.Label{
		Name:        gh.Ptr(advisoryLabelName),
		Description: gh.Ptr(advisoryLabelDesc),
		Color:       gh.Ptr(advisoryLabelClr),
	})
	if labelErr != nil && !strings.Contains(labelErr.Error(), "already_exists") {
		return
	}
	_, _, _ = c.client.Issues.AddLabelsToIssue(ctx, owner, repo, issueNum, []string{advisoryLabelName})
}

// findDigestComment returns the ID of the digest comment this client should
// edit, or 0 if none exists. It is the narrow form of findDigestCommentDetail,
// kept because most callers only need the ID.
func (c *Client) findDigestComment(ctx context.Context, owner, repo string, issueNum int) (int, error) {
	d, err := c.findDigestCommentDetail(ctx, owner, repo, issueNum)
	return d.id, err
}

// digestComment is the existing digest comment on a target, used both as the
// edit destination and as the restart-safe baseline for repeat suppression
// (#5507): its body is what the pending digest is compared against, and its
// last-update time is what the zero-finding cap measures from.
type digestComment struct {
	// id is the comment ID to edit, 0 when no adoptable digest comment exists.
	id int
	// body is the comment's current rendered body.
	body string
	// updatedAt is when the comment was last written.
	updatedAt time.Time
}

// found reports whether an existing digest comment was located.
func (d digestComment) found() bool { return d.id > 0 }

func (c *Client) findDigestCommentDetail(ctx context.Context, owner, repo string, issueNum int) (digestComment, error) {
	// #5522: scan newest-first and paginate. See advisoryDigestScanMaxPages
	// for the bound and for what happens when it is reached.
	opts := &gh.IssueListCommentsOptions{
		Sort:      gh.Ptr("created"),
		Direction: gh.Ptr("desc"),
		ListOptions: gh.ListOptions{
			PerPage: advisoryDigestCommentsPerPage,
		},
	}
	var scan digestScan
	pages := 0
	for {
		comments, resp, err := c.client.Issues.ListComments(ctx, owner, repo, issueNum, opts)
		if err != nil {
			// A partial scan that already found a usable fallback still
			// beats creating a duplicate, so surface the error but keep
			// whatever the earlier pages turned up.
			return c.resolveDigestScan(owner, repo, issueNum, scan.botAuthored, &scan), err
		}
		pages++
		found, done := c.scanDigestPage(comments, &scan)
		if done {
			return c.resolveDigestScan(owner, repo, issueNum, found, &scan), nil
		}
		if resp == nil || resp.NextPage == 0 {
			return c.resolveDigestScan(owner, repo, issueNum, scan.botAuthored, &scan), nil
		}
		if pages >= advisoryDigestScanMaxPages {
			c.logger.Warn("advisory digest comment scan hit its page cap — treating the digest as absent, which will CREATE a new one",
				slog.String("repo", owner+"/"+repo),
				slog.Int("issue", issueNum),
				slog.Int("pages_scanned", pages),
				slog.Int("comments_scanned", pages*advisoryDigestCommentsPerPage))
			return c.resolveDigestScan(owner, repo, issueNum, scan.botAuthored, &scan), nil
		}
		opts.Page = resp.NextPage
	}
}

// digestScan carries state across the pages of one digest-comment scan.
type digestScan struct {
	// botAuthored is the newest bot-authored-but-not-provably-ours digest
	// comment, kept as a fallback when no exact match turns up.
	botAuthored digestComment
	// foreign is the newest digest comment this App can never edit (human
	// authored), recorded so the resolution can report it ONCE per issue
	// together with the action taken (#16439) instead of warning on every
	// cycle the comment is seen.
	foreign       digestComment
	foreignAuthor string
}

// scanDigestPage applies the authorship rules to one page of comments. It
// returns (comment, true) when it has found the definitive digest to edit and
// the scan can stop, or (_, false) to continue to the next page. A
// bot-authored-but-not-provably-ours comment is remembered in scan.botAuthored
// as a fallback rather than ending the scan, so a later page can still yield
// an exact match. A foreign-authored digest comment is NEVER selected: it is
// only noted in scan.foreign so the resolution can log it.
func (c *Client) scanDigestPage(comments []*gh.IssueComment, scan *digestScan) (digestComment, bool) {
	for _, comment := range comments {
		if !isAdvisoryDigestBody(comment.GetBody()) {
			continue
		}
		if c.appAuth == nil {
			// Token (PAT) client: historical prefix-only match. The credential
			// may legitimately be the human who authored the comment, and
			// authorship cannot be verified without an extra /user round trip.
			return digestCommentFrom(comment), true
		}
		login := comment.GetUser().GetLogin()
		if c.appBotLogin != "" && login == c.appBotLogin {
			// Exactly our own bot comment — the one credential-safe choice.
			return digestCommentFrom(comment), true
		}
		if strings.HasSuffix(login, "[bot]") || comment.GetUser().GetType() == "Bot" {
			// Bot-authored but not provably ours (bot login unknown, or a slug
			// mismatch between config and the real App). Remember the first as
			// a fallback rather than skipping it: refusing our own comment on
			// a misconfigured slug would create a duplicate every cycle.
			// "First" is now the NEWEST such comment, since the scan runs
			// newest-first.
			if !scan.botAuthored.found() {
				scan.botAuthored = digestCommentFrom(comment)
			}
			continue
		}
		// A digest comment this App can never edit — e.g. one left behind by
		// the removed user-token fallback (#1927), authored by a human. GitHub
		// hard-forbids an App from editing a foreign-authored comment (403
		// "Resource not accessible by integration") no matter what the
		// installation grants, so adopting it wedges the digest forever
		// (kalantar-msb/soft-reflective#1). Never select it; the scan goes on
		// to re-pin to an App-authored digest further down the issue, and if
		// there is none a fresh App-authored one is created and every later
		// cycle edits THAT one, so nothing is duplicated per cycle.
		if !scan.foreign.found() {
			scan.foreign = digestCommentFrom(comment)
			scan.foreignAuthor = login
		}
	}
	return digestComment{}, false
}

// resolveDigestScan finalizes one scan: it reports a foreign-authored digest
// comment ONCE per issue per process at Warn — with the action taken — and
// at Debug thereafter (#16439). Before the fix the Warn fired on every cycle
// the human comment was listed (~every 5 minutes on
// torch-spyre/spyre-inference#406) and never settled, because the comment
// stays on the issue forever.
func (c *Client) resolveDigestScan(owner, repo string, issueNum int, chosen digestComment, scan *digestScan) digestComment {
	if !scan.foreign.found() {
		return chosen
	}
	action := "creating a fresh App-authored digest comment"
	if chosen.found() {
		action = fmt.Sprintf("re-pinned to App-authored digest comment %d", chosen.id)
	}
	key := fmt.Sprintf("%s/%s#%d", owner, repo, issueNum)
	c.advisoryMu.Lock()
	warned := c.advisoryForeignDigestWarned[key]
	if c.advisoryForeignDigestWarned == nil {
		c.advisoryForeignDigestWarned = make(map[string]bool)
	}
	c.advisoryForeignDigestWarned[key] = true
	c.advisoryMu.Unlock()
	attrs := []any{
		slog.String("repo", owner+"/"+repo),
		slog.Int("issue", issueNum),
		slog.Int("comment_id", scan.foreign.id),
		slog.String("author", scan.foreignAuthor),
		slog.String("action", action),
	}
	const msg = "skipping advisory digest comment not authored by this App — an installation token can never edit it"
	if warned {
		c.logger.Debug(msg, attrs...)
	} else {
		c.logger.Warn(msg, attrs...)
	}
	return chosen
}

// digestCommentFrom projects the fields the post path needs out of a forge
// comment. UpdatedAt is preferred over CreatedAt: the digest comment is EDITED
// in place, so the last write — not the original creation — is what the
// zero-finding cap must measure from. A comment that has never been edited
// reports UpdatedAt == CreatedAt, so the fallback is only for forges that omit
// it entirely.
func digestCommentFrom(comment *gh.IssueComment) digestComment {
	at := comment.GetUpdatedAt().Time
	if at.IsZero() {
		at = comment.GetCreatedAt().Time
	}
	return digestComment{
		id:        int(comment.GetID()),
		body:      comment.GetBody(),
		updatedAt: at,
	}
}

func (c *Client) findAdvisoryIssue(ctx context.Context, owner, repo string) (int, error) {
	// ForgeState cache first (#13378): a memoized or labelled advisory issue
	// resolves from the cache with at most one targeted GET, so the search
	// and the paginated lists below only run when the cache cannot answer.
	num, err := c.findAdvisoryIssueCached(ctx, owner, repo)
	if err == nil {
		c.rememberAdvisoryIssue(owner+"/"+repo, num)
		return num, nil
	}
	if !errors.Is(err, errAdvisoryCacheMiss) {
		return 0, err
	}
	num, err = c.findAdvisoryIssueListed(ctx, owner, repo)
	if err == nil && num > 0 {
		c.rememberAdvisoryIssue(owner+"/"+repo, num)
	}
	return num, err
}

// findAdvisoryIssueListed is the search → label list → title scan → closed
// reuse path that runs when the ForgeState cache cannot answer.
func (c *Client) findAdvisoryIssueListed(ctx context.Context, owner, repo string) (int, error) {
	// Use search API to find the advisory issue across all open issues,
	// regardless of how many issues the repo has.
	query := fmt.Sprintf(`repo:%s/%s is:issue is:open in:title "%s"`, owner, repo, advisoryTitle)
	result, _, err := c.client.Search.Issues(ctx, query, &gh.SearchOptions{
		ListOptions: gh.ListOptions{PerPage: 5},
	})
	if err == nil {
		for _, issue := range result.Issues {
			if isAdvisoryTitle(issue.GetTitle()) {
				return issue.GetNumber(), nil
			}
		}
	} else {
		c.logger.Warn("search API failed, falling back to label filter", slog.String("error", err.Error()))
	}

	// Fallback 1: list by label (works when search API is unavailable)
	opts := &gh.IssueListByRepoOptions{
		State:       "open",
		Labels:      []string{advisoryLabelName},
		ListOptions: gh.ListOptions{PerPage: 10},
	}
	issues, _, listErr := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
	if listErr == nil {
		for _, issue := range issues {
			if isAdvisoryTitle(issue.GetTitle()) {
				return issue.GetNumber(), nil
			}
		}
	}

	// Fallback 2: scan recent open issues by title (handles the case where
	// the label was never applied — prevents duplicate advisory issues)
	const maxPagesToScan = 3
	listOpts := &gh.IssueListByRepoOptions{
		State:       "open",
		Sort:        "created",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 50, Page: 1},
	}
	for page := 0; page < maxPagesToScan; page++ {
		allIssues, _, scanErr := c.client.Issues.ListByRepo(ctx, owner, repo, listOpts)
		if scanErr != nil {
			break
		}
		for _, issue := range allIssues {
			if issue.IsPullRequest() {
				continue
			}
			if isAdvisoryTitle(issue.GetTitle()) {
				c.logger.Info("found advisory issue via title scan (missing label)", slog.Int("number", issue.GetNumber()))
				c.ensureAdvisoryLabel(ctx, owner, repo, issue.GetNumber())
				return issue.GetNumber(), nil
			}
		}
		if len(allIssues) < 50 {
			break
		}
		listOpts.ListOptions.Page++
	}

	// Fallback 3: a CLOSED advisory issue is REUSED, not replaced (#4167).
	// The issue says "do not close this issue", but people close it anyway —
	// and creating a fresh one then splits the digest: the hive writes to the
	// new issue while everyone who subscribed to the old one watches a comment
	// that never updates again, which reads exactly like a wedged digest. So
	// reopen the most recent closed one and keep posting to the URL people
	// already follow. Only after this finds nothing does the caller create.
	// A person's close is a decision, not an accident: that issue stays
	// closed and the caller files a new one (advisory_person_close.go).
	if num, ok := c.findClosedAdvisoryIssue(ctx, owner, repo); ok && c.advisoryReusable(ctx, owner, repo, num, nil) {
		if _, _, err := c.client.Issues.Edit(ctx, owner, repo, num, &gh.IssueRequest{State: gh.Ptr("open")}); err != nil {
			// Cannot reopen (permissions, locked). Report NOT-FOUND rather than
			// the closed number: posting a digest to a closed issue would be
			// invisible, and the caller's create path at least yields a live one.
			c.logger.Warn("found closed advisory issue but could not reopen it",
				slog.Int("number", num), slog.String("error", err.Error()))
			return 0, nil
		}
		c.logger.Info("reopened closed advisory issue instead of creating a duplicate",
			slog.String("repo", repo), slog.Int("number", num))
		c.ensureAdvisoryLabel(ctx, owner, repo, num)
		return num, nil
	}
	return 0, nil
}

// findClosedAdvisoryIssue returns the most recently updated CLOSED advisory
// issue for a repo, if one exists. Split out from findAdvisoryIssue so the
// "reuse the issue people already subscribe to" rule is testable on its own.
func (c *Client) findClosedAdvisoryIssue(ctx context.Context, owner, repo string) (int, bool) {
	opts := &gh.IssueListByRepoOptions{
		State:       "closed",
		Sort:        "updated",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 50, Page: 1},
	}
	issues, _, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
	if err != nil {
		return 0, false
	}
	for _, issue := range issues {
		if issue.IsPullRequest() {
			continue
		}
		if isAdvisoryTitle(issue.GetTitle()) {
			return issue.GetNumber(), true
		}
	}
	return 0, false
}
