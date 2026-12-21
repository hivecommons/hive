package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The single-PR read endpoint for a Clanker reviewer
// (GET /api/contribute/pr-read).
//
// A resident reviewer inside the hive pod reads a PR from the hive's own
// caches and from `gh`, which the pod shares with everything else. An off-pod
// reviewer has no such cache: before this endpoint every review turn spent
// dozens of calls on `gh pr view`, `gh pr diff`, `gh pr checks` and a fresh
// checkout, all charged to the same shared 5000/hour budget the fleet needs to
// do work. That is the second half of the budget problem the negative token
// cache addresses.
//
// This endpoint answers the read a review actually needs in one request:
// repo, number, head SHA, title, author, base, the changed files with their
// patch hunks, and the head's check summary. It is served through the hive's
// own GitHub App credential (deps.GHClient is App-authenticated), so the
// caller holds no GitHub credential at all.
//
// Auth mirrors the review queue (handleContributeReviewQueue): the caller's
// GitHub identity is resolved server-side, and only a login holding the
// explicit Clanker reviewer grant passes. On top of that, the repo must be
// named on the caller's reviewer grant — review.external_verdicts.grants is
// the only place a reviewer's repositories are written down, so an ungranted
// repo is refused before any GitHub read happens.
//
// Caching mirrors the stage tracker: a per-server memoised payload with a
// short TTL, dropped by a webhook delivery for the PR it names. The TTL is
// short because a review is about a specific head and a stale diff is worse
// than a slow one; invalidation is what keeps a respond-to-review turn from
// waiting out the TTL after a push.

const (
	// prReadCacheTTL is how long one PR's payload is served from memory.
	// Short on purpose: a reviewer may be reading a PR the author is actively
	// pushing to, and the webhook invalidation below covers the common case
	// but not every delivery.
	prReadCacheTTL = 60 * time.Second
	// prReadCacheMaxEntries bounds the memo so a long-lived hive cannot grow
	// it without limit across every PR it has ever been asked about.
	prReadCacheMaxEntries = 256
	// prReadFilesPerPage and prReadMaxFiles cap the file listing. GitHub
	// serves at most 3000 files; a reviewer cannot read more than a few
	// hundred hunks in one turn anyway, so the payload says it was truncated
	// rather than spending the budget paging through an XXL PR.
	prReadFilesPerPage = 100
	prReadMaxFiles     = 300
	// prReadMaxCheckRuns caps the check-run summary the same way.
	prReadMaxCheckRuns = 100
	// prReadGitHubTimeout bounds the whole build. A reviewer is waiting on
	// this request; a hung GitHub call must not hold the turn open.
	prReadGitHubTimeout = 20 * time.Second
)

// prReadSource values report where a payload came from.
const (
	prReadSourceFresh = "fresh"
	prReadSourceCache = "cache"
)

// prReadFile is one changed file. Patch carries the unified-diff hunk text
// GitHub returns for a text file; it is absent for a binary file, for a file
// whose diff GitHub refused (too large), and past the file cap.
type prReadFile struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Changes   int    `json:"changes"`
	Patch     string `json:"patch,omitempty"`
	// PatchMissing says the patch is absent because GitHub supplied none
	// (binary or too large), not because the reviewer sent a field filter.
	PatchMissing bool `json:"patch_missing,omitempty"`
}

// prReadCheck is one check run on the head.
type prReadCheck struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	URL        string `json:"url,omitempty"`
}

// prReadChecks is the head's check summary. State is the one word a reviewer
// needs (success, failure, pending, mixed, none); the counts and runs explain
// it. CombinedState is GitHub's legacy commit-status state for the same head,
// which prow-era repositories still report through statuses rather than checks.
type prReadChecks struct {
	State         string        `json:"state"`
	Total         int           `json:"total"`
	Passed        int           `json:"passed"`
	Failed        int           `json:"failed"`
	Pending       int           `json:"pending"`
	Skipped       int           `json:"skipped"`
	CombinedState string        `json:"combined_state,omitempty"`
	Truncated     bool          `json:"truncated,omitempty"`
	Runs          []prReadCheck `json:"runs"`
}

// prReadResponse is the GET /api/contribute/pr-read payload.
type prReadResponse struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	Author string `json:"author"`
	// Body is the author's description. It is sent because the reviewer
	// policy reads it second, as evidence for intent, duplicates and claims
	// the diff does not implement; without it a review still needs a
	// `gh pr view` for the prose alone.
	Body      string       `json:"body,omitempty"`
	Base      string       `json:"base"`
	BaseSHA   string       `json:"base_sha,omitempty"`
	HeadSHA   string       `json:"head_sha"`
	Draft     bool         `json:"draft"`
	State     string       `json:"state"`
	Files     []prReadFile `json:"files"`
	Truncated bool         `json:"files_truncated,omitempty"`
	Checks    prReadChecks `json:"checks"`
	// RequestedHeadSHA echoes the optional ?head= the caller was assigned.
	// HeadMismatch is set when the PR has moved since: the payload still
	// describes the CURRENT head, and the reviewer can tell the assignment is
	// stale instead of re-reviewing a head the hive already judged.
	RequestedHeadSHA string    `json:"requested_head_sha,omitempty"`
	HeadMismatch     bool      `json:"head_mismatch,omitempty"`
	GeneratedAt      time.Time `json:"generated_at"`
	Source           string    `json:"source"`
}

// prReadCacheEntry is one memoised payload.
type prReadCacheEntry struct {
	resp    prReadResponse
	builtAt time.Time
}

// prReadCacheStore is one server's memo, guarded by its own mutex while the
// slow build runs outside it.
type prReadCacheStore struct {
	mu      sync.Mutex
	entries map[string]prReadCacheEntry
}

// prReadCaches maps a server to its memo. A package-level registry, the same
// shape reviewQueueHistoryByServer uses (api_review_queue.go), keeps this
// cache off the Server struct: the api-reference cites server.go by line, so a
// field added there rewrites citations for routes this change never touches.
var prReadCaches sync.Map // *Server -> *prReadCacheStore

// prReadCache returns this server's memo, creating it on first use.
func (s *Server) prReadCache() *prReadCacheStore {
	if s == nil {
		return nil
	}
	store := &prReadCacheStore{entries: map[string]prReadCacheEntry{}}
	actual, _ := prReadCaches.LoadOrStore(s, store)
	return actual.(*prReadCacheStore)
}

// prReadCacheKey names one PR. GitHub repo names are case-insensitive, so the
// key is lowercased to keep one PR from holding two entries.
func prReadCacheKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// prReadCached returns a payload younger than the TTL.
func (s *Server) prReadCached(repo string, number int, now time.Time) (prReadResponse, bool) {
	store := s.prReadCache()
	if store == nil {
		return prReadResponse{}, false
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	entry, ok := store.entries[prReadCacheKey(repo, number)]
	if !ok || now.Sub(entry.builtAt) >= prReadCacheTTL {
		return prReadResponse{}, false
	}
	return entry.resp, true
}

// prReadStore memoises one payload, dropping expired entries first and one
// arbitrary entry when the cache is still at its cap: the cap exists to bound
// memory, not to make a hot PR evict before a cold one.
func (s *Server) prReadStore(repo string, number int, resp prReadResponse, now time.Time) {
	store := s.prReadCache()
	if store == nil {
		return
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for key, entry := range store.entries {
		if now.Sub(entry.builtAt) >= prReadCacheTTL {
			delete(store.entries, key)
		}
	}
	for key := range store.entries {
		if len(store.entries) < prReadCacheMaxEntries {
			break
		}
		delete(store.entries, key)
	}
	store.entries[prReadCacheKey(repo, number)] = prReadCacheEntry{resp: resp, builtAt: now}
}

// invalidatePRReadCache drops one PR's payload, the way a webhook delivery for
// that PR drops the tracker body.
func (s *Server) invalidatePRReadCache(repo string, number int) {
	if s == nil || number <= 0 {
		return
	}
	store := s.prReadCache()
	store.mu.Lock()
	delete(store.entries, prReadCacheKey(repo, number))
	store.mu.Unlock()
}

// invalidatePRReadRepo drops every PR payload for a repo, for a CI-evidence
// change that names a head rather than a PR.
func (s *Server) invalidatePRReadRepo(repo string) {
	if s == nil {
		return
	}
	prefix := strings.ToLower(strings.TrimSpace(repo)) + "#"
	store := s.prReadCache()
	store.mu.Lock()
	for key := range store.entries {
		if strings.HasPrefix(key, prefix) {
			delete(store.entries, key)
		}
	}
	store.mu.Unlock()
}

// prReadRepoAllowed reports whether login may read PRs in repo: the repo must
// be served through GitHub (no Forgejo or GitLab repo has a GitHub App
// credential) and it must be named on the caller's reviewer grant.
func (s *Server) prReadRepoAllowed(login, repo string) (bool, string) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false, clankerConfigUnavailableReason
	}
	cfg := s.deps.Config
	if !cfg.RepoOnGitHub(repo) {
		return false, fmt.Sprintf("repository %q is not served through GitHub by this hive, so there is no App credential to read it with", repo)
	}
	return cfg.Review.ExternalVerdicts.Allowed(login, repo, cfg.ManagedRepos())
}

// splitRepoSlug splits "owner/name" exactly once. A slug with any other shape
// is refused before it reaches an API path.
func splitRepoSlug(repo string) (owner, name string, ok bool) {
	parts := strings.Split(strings.TrimSpace(repo), "/")
	if len(parts) != 2 {
		return "", "", false
	}
	owner, name = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if owner == "" || name == "" {
		return "", "", false
	}
	return owner, name, true
}

// handleContributePRRead serves GET /api/contribute/pr-read?repo=<owner/name>
// &number=<n>[&head=<sha>]: one PR as a reviewer needs it, served from the
// hive's App credential. The optional head is the SHA the caller was assigned;
// when the PR has moved past it the answer says so and describes the current
// head.
func (s *Server) handleContributePRRead(w http.ResponseWriter, r *http.Request) {
	login, failure := s.resolveVerifiedContributorIdentityDetail(r)
	if login == "" {
		s.recordClankerGateRefusal("", "reviewer", "GitHub identity required to read a pull request")
		refuseUnverifiedGitHubIdentity(w, failure, "GitHub identity required to read a pull request")
		return
	}
	if allowed, reason, _ := s.localClankerGate(login, "reviewer"); !allowed {
		jsonError(w, "reviewer role not permitted: "+reason, http.StatusForbidden)
		return
	}

	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if _, _, ok := splitRepoSlug(repo); !ok {
		jsonError(w, "repo must be an \"owner/name\" slug", http.StatusBadRequest)
		return
	}
	if allowed, reason := s.prReadRepoAllowed(login, repo); !allowed {
		// The audit and log key must not carry caller input: the repo string is
		// unbounded, and varying it could mint a fresh warnGate key per request.
		s.recordClankerGateRefusal(login, "reviewer", "repository outside the reviewer grant")
		jsonError(w, "repository not permitted: "+reason, http.StatusForbidden)
		return
	}
	number, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("number")))
	if err != nil || number <= 0 {
		jsonError(w, "number must be a positive pull request number", http.StatusBadRequest)
		return
	}

	now := time.Now().UTC()
	resp, ok := s.prReadCached(repo, number, now)
	source := prReadSourceCache
	if !ok {
		resp, err = s.buildPRRead(r.Context(), repo, number, now)
		if err != nil {
			status, msg := prReadErrorResponse(err)
			jsonError(w, msg, status)
			return
		}
		s.prReadStore(repo, number, resp, now)
		source = prReadSourceFresh
	}
	resp.Source = source

	// The assignment's head is a hint, never a filter: a caller asking about a
	// head the PR has moved past still gets the current PR, plus a flag saying
	// its assignment is stale.
	if requested := strings.TrimSpace(r.URL.Query().Get("head")); requested != "" {
		resp.RequestedHeadSHA = requested
		resp.HeadMismatch = !strings.EqualFold(requested, resp.HeadSHA)
	}

	// One PR is not contributor data worth a shared cache: the answer is
	// scoped to the caller's grant, so no intermediary may reuse it.
	w.Header().Set("Cache-Control", "private, no-store")
	jsonResponse(w, resp)
}

// prReadError is a build failure carrying the HTTP status the handler should
// answer with.
type prReadError struct {
	status int
	msg    string
}

func (e *prReadError) Error() string { return e.msg }

// prReadErrorResponse maps a build error onto a status and a caller-safe
// message. GitHub's own message is never echoed: it can name installation
// internals, and the caller cannot act on it.
func prReadErrorResponse(err error) (int, string) {
	var pre *prReadError
	if errors.As(err, &pre) {
		return pre.status, pre.msg
	}
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		switch ghErr.Response.StatusCode {
		case http.StatusNotFound:
			return http.StatusNotFound, "pull request not found (or the hive's App cannot see it)"
		case http.StatusForbidden:
			return http.StatusForbidden, "the hive's App is not permitted to read this pull request"
		}
	}
	return http.StatusBadGateway, "could not read the pull request from GitHub"
}

// buildPRRead reads one PR, its changed files and its head's checks.
func (s *Server) buildPRRead(ctx context.Context, repo string, number int, now time.Time) (prReadResponse, error) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return prReadResponse{}, &prReadError{status: http.StatusServiceUnavailable, msg: "pull request reads are not available on this hive: no GitHub client"}
	}
	// deps.GHClient is the hive's App-authenticated client: the caller never
	// supplies, holds or sees a GitHub credential on this path.
	client := s.deps.GHClient.GoGitHub()
	if client == nil {
		return prReadResponse{}, &prReadError{status: http.StatusServiceUnavailable, msg: "pull request reads are not available on this hive: no GitHub client"}
	}
	owner, name, ok := splitRepoSlug(repo)
	if !ok {
		return prReadResponse{}, &prReadError{status: http.StatusBadRequest, msg: "repo must be an \"owner/name\" slug"}
	}

	ctx, cancel := context.WithTimeout(ctx, prReadGitHubTimeout)
	defer cancel()

	pr, _, err := client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return prReadResponse{}, err
	}

	files, truncated, err := readPRFiles(ctx, client, owner, name, number)
	if err != nil {
		return prReadResponse{}, err
	}

	resp := prReadResponse{
		Repo:        repo,
		Number:      pr.GetNumber(),
		Title:       pr.GetTitle(),
		Author:      pr.GetUser().GetLogin(),
		Body:        pr.GetBody(),
		Base:        pr.GetBase().GetRef(),
		BaseSHA:     pr.GetBase().GetSHA(),
		HeadSHA:     pr.GetHead().GetSHA(),
		Draft:       pr.GetDraft(),
		State:       pr.GetState(),
		Files:       files,
		Truncated:   truncated,
		Checks:      readPRChecks(ctx, client, owner, name, pr.GetHead().GetSHA()),
		GeneratedAt: now,
	}
	return resp, nil
}

// readPRFiles pages the file listing up to prReadMaxFiles.
func readPRFiles(ctx context.Context, client *gh.Client, owner, name string, number int) (files []prReadFile, truncated bool, err error) {
	for page := 1; ; page++ {
		perPage := prReadFilesPerPage
		if remaining := prReadMaxFiles - len(files); remaining < perPage {
			perPage = remaining
		}
		if perPage <= 0 {
			return files, true, nil
		}
		batch, resp, err := client.PullRequests.ListFiles(ctx, owner, name, number, &gh.ListOptions{Page: page, PerPage: perPage})
		if err != nil {
			return nil, false, err
		}
		for _, f := range batch {
			if len(files) >= prReadMaxFiles {
				return files, true, nil
			}
			file := prReadFile{
				Filename:  f.GetFilename(),
				Status:    f.GetStatus(),
				Additions: f.GetAdditions(),
				Deletions: f.GetDeletions(),
				Changes:   f.GetChanges(),
				Patch:     f.GetPatch(),
			}
			file.PatchMissing = file.Patch == ""
			files = append(files, file)
		}
		if resp == nil || resp.NextPage == 0 {
			return files, false, nil
		}
	}
}

// readPRChecks summarises the head's check runs plus its legacy combined
// commit status. A check read that fails is not a failed review: the summary
// says none rather than failing the whole endpoint, because the diff is the
// part the review cannot do without.
func readPRChecks(ctx context.Context, client *gh.Client, owner, name, head string) prReadChecks {
	checks := prReadChecks{State: "none", Runs: []prReadCheck{}}
	if head == "" {
		return checks
	}

	runs, resp, err := client.Checks.ListCheckRunsForRef(ctx, owner, name, head, &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: prReadMaxCheckRuns}})
	if err == nil && runs != nil {
		for _, run := range runs.CheckRuns {
			if len(checks.Runs) >= prReadMaxCheckRuns {
				checks.Truncated = true
				break
			}
			conclusion := strings.ToLower(run.GetConclusion())
			status := strings.ToLower(run.GetStatus())
			checks.Runs = append(checks.Runs, prReadCheck{
				Name:       run.GetName(),
				Status:     status,
				Conclusion: conclusion,
				URL:        run.GetHTMLURL(),
			})
			switch {
			case status != "completed" || conclusion == "":
				checks.Pending++
			case conclusion == "success" || conclusion == "neutral":
				checks.Passed++
			case conclusion == "skipped":
				checks.Skipped++
			default:
				// failure, timed_out, cancelled, action_required, stale: any
				// of these means CI is not green.
				checks.Failed++
			}
		}
		if runs.GetTotal() > len(checks.Runs) {
			checks.Truncated = true
		}
	}
	if resp != nil && resp.NextPage != 0 {
		checks.Truncated = true
	}

	// Prow-era repositories report a green run through commit statuses, not
	// check runs, so the summary is incomplete without them.
	if combined, _, err := client.Repositories.GetCombinedStatus(ctx, owner, name, head, &gh.ListOptions{PerPage: 1}); err == nil && combined != nil {
		checks.CombinedState = combined.GetState()
	}

	checks.Total = checks.Passed + checks.Failed + checks.Pending + checks.Skipped
	switch {
	case checks.Failed > 0:
		checks.State = "failure"
	case checks.Pending > 0:
		checks.State = "pending"
	case checks.Total > 0:
		// Green checks over a non-green legacy status is still not green.
		if checks.CombinedState == "" || checks.CombinedState == "success" {
			checks.State = "success"
		} else {
			checks.State = "failure"
		}
	case checks.CombinedState != "":
		checks.State = checks.CombinedState
	}
	return checks
}
