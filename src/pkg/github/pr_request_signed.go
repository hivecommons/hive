package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/prosefilter"
)

// signedCommitResult reports what reauthorBranchSigned did.
type signedCommitResult struct {
	// OID is the new signed commit's sha; empty when Skipped is set.
	OID string
	// Replaced is how many agent commits the signed commit stands in for.
	Replaced int
	// Skipped explains why the branch was left as pushed; empty on success.
	Skipped string
}

// signedCommitMaxBytes caps the decoded size of all blobs sent in one
// createCommitOnBranch request. GitHub accepts far larger GraphQL bodies than
// an agent test PR ever needs; the cap keeps a runaway generated file from
// turning into a multi-minute upload on the watcher goroutine.
const signedCommitMaxBytes = 20 << 20

// signedCommitScratchPrefix names the throwaway ref the signed commit is built
// on. Under refs/heads so createCommitOnBranch (which only takes a branch) can
// target it; namespaced so it can never collide with an agent's own branch and
// is obvious in `git ls-remote` if a crash ever leaves one behind.
const signedCommitScratchPrefix = "hive-signed/"

// errSignedCommitSkip marks a deliberate fall-back (unsupported change, moved
// head) as opposed to an API failure. Both skip; only the message differs.
var errSignedCommitSkip = errors.New("signed commit skipped")

// signedHeadMovedError marks the one deliberate skip that is transient: the
// head moved while the signed commit was being built. It still unwraps to
// errSignedCommitSkip; the follow-up reconciler (#9364) uses the type to retry
// on its next pass instead of settling the head as unsignable.
type signedHeadMovedError struct{ error }

func (e signedHeadMovedError) Unwrap() error { return e.error }

// signedGraphQLError is a non-2xx answer from the createCommitOnBranch
// mutation. The follow-up reconciler reads the status to tell a refusal
// (4xx, which a retry cannot change) from an outage (5xx).
type signedGraphQLError struct {
	status int
	body   string
}

func (e *signedGraphQLError) Error() string {
	return fmt.Sprintf("graphql HTTP %d: %s", e.status, e.body)
}

// signedAPIRefusal reports whether err is a definite 4xx answer from GitHub
// (REST or GraphQL): the same request will be refused again, so retrying the
// same head is pointless. A 5xx, a network error, or a context error is not.
func signedAPIRefusal(err error) bool {
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		return ghErr.Response.StatusCode/100 == 4
	}
	var gqlErr *signedGraphQLError
	if errors.As(err, &gqlErr) {
		return gqlErr.status/100 == 4
	}
	return false
}

// SetSignedCommits installs the toggle read before every PR-open request. nil
// (or a func returning false) leaves branches exactly as the agent pushed them.
func (c *Client) SetSignedCommits(fn func() bool) {
	if c == nil {
		return
	}
	c.prSignedCommits = fn
}

// reauthorBranchSigned rewrites req.Head to a single GitHub-signed commit
// carrying the same tree and the agents' messages. It never returns an error:
// a failure of any kind is a Skipped result and the branch is untouched.
func (c *Client) reauthorBranchSigned(ctx context.Context, req PRRequest) signedCommitResult {
	if c == nil || c.client == nil {
		return signedCommitResult{Skipped: "no GitHub client"}
	}
	if reason := invalidHeadReason(req.Head); reason != "" {
		return signedCommitResult{Skipped: "head is not a branch: " + reason}
	}
	owner, repo := c.splitRepo(strings.TrimSpace(req.Repo))
	head := strings.TrimSpace(req.Head)
	base := strings.TrimSpace(req.Base)
	if base == "" {
		resolved, err := c.DefaultBranch(ctx, owner, repo)
		if err != nil {
			return signedCommitResult{Skipped: "resolving the base branch: " + err.Error()}
		}
		base = resolved
	}
	// A branch that already has an open PR is someone's review in progress; a
	// force-update under it is not this step's call. CreatePR will reuse that
	// PR exactly as before.
	if existing, err := c.findOpenPRForHead(ctx, owner, repo, head); err == nil && existing != nil {
		return signedCommitResult{Skipped: fmt.Sprintf("open PR #%d already exists for head %s; left the branch as pushed", existing.GetNumber(), head)}
	}
	oid, replaced, err := c.signBranch(ctx, owner, repo, base, head)
	if err != nil {
		return signedCommitResult{Skipped: err.Error()}
	}
	return signedCommitResult{OID: oid, Replaced: replaced}
}

// signBranch does the work of reauthorBranchSigned once the inputs are
// resolved. Errors wrapping errSignedCommitSkip are deliberate refusals; any
// other error is an API failure. Either way the caller falls back.
func (c *Client) signBranch(ctx context.Context, owner, repo, base, head string) (oid string, replaced int, err error) {
	comparison, _, err := c.client.Repositories.CompareCommits(ctx, owner, repo, base, head, nil)
	if err != nil {
		return "", 0, fmt.Errorf("comparing %s...%s: %w", base, head, c.diagnoseCompareFailure(ctx, owner, repo, base, head, err))
	}
	if comparison == nil || comparison.GetMergeBaseCommit().GetSHA() == "" {
		return "", 0, fmt.Errorf("comparing %s...%s: GitHub returned no merge base", base, head)
	}
	if len(comparison.Commits) == 0 || len(comparison.Files) == 0 {
		return "", 0, fmt.Errorf("%w: %s has no changes against %s", errSignedCommitSkip, head, base)
	}
	if len(comparison.Files) >= githubCompareFileLimit {
		return "", 0, fmt.Errorf("%w: the change touches %d or more files, past the compare API's file list", errSignedCommitSkip, githubCompareFileLimit)
	}
	mergeBase := comparison.GetMergeBaseCommit().GetSHA()

	headRef, _, err := c.client.Git.GetRef(ctx, owner, repo, "heads/"+head)
	if err != nil {
		return "", 0, fmt.Errorf("reading ref heads/%s: %w", head, err)
	}
	headSHA := headRef.GetObject().GetSHA()
	if headSHA == "" {
		return "", 0, fmt.Errorf("reading ref heads/%s: empty sha", head)
	}

	changes, err := c.collectSignedFileChanges(ctx, owner, repo, headSHA, comparison.Files)
	if err != nil {
		return "", 0, err
	}
	headline, body := signedCommitMessage(comparison.Commits)
	body = ensureSignedOffBy(body, c.appBotLogin)

	// Scratch ref at the merge base. Delete a leftover from a crashed run
	// first: CreateRef 422s on an existing ref.
	scratch := signedCommitScratchPrefix + head
	_, _ = c.client.Git.DeleteRef(ctx, owner, repo, "heads/"+scratch)
	if _, _, err := c.client.Git.CreateRef(ctx, owner, repo, &gh.Reference{
		Ref:    gh.Ptr("refs/heads/" + scratch),
		Object: &gh.GitObject{SHA: gh.Ptr(mergeBase)},
	}); err != nil {
		return "", 0, fmt.Errorf("creating scratch ref %s at %s: %w", scratch, mergeBase, err)
	}
	// From here on the scratch ref exists; remove it on every exit.
	defer func() { _, _ = c.client.Git.DeleteRef(ctx, owner, repo, "heads/"+scratch) }()

	newOID, err := c.createCommitOnBranch(ctx, owner+"/"+repo, scratch, mergeBase, headline, body, changes)
	if err != nil {
		return "", 0, fmt.Errorf("createCommitOnBranch on %s: %w", scratch, err)
	}

	// The agent may have pushed again while we worked. Its newer commits are
	// not in the signed commit, so replacing them would silently drop work:
	// re-read the head and refuse if it moved. (Not atomic with the update —
	// GitHub's ref API has no compare-and-swap — but it closes the window to
	// one round trip, and the alternative is a rewrite we cannot verify.)
	current, _, err := c.client.Git.GetRef(ctx, owner, repo, "heads/"+head)
	if err != nil {
		return "", 0, fmt.Errorf("re-reading ref heads/%s before update: %w", head, err)
	}
	if current.GetObject().GetSHA() != headSHA {
		return "", 0, signedHeadMovedError{fmt.Errorf("%w: %s moved from %s to %s while the signed commit was being built; left as pushed", errSignedCommitSkip, head, shortSHA(headSHA), shortSHA(current.GetObject().GetSHA()))}
	}
	if _, _, err := c.client.Git.UpdateRef(ctx, owner, repo, &gh.Reference{
		Ref:    gh.Ptr("refs/heads/" + head),
		Object: &gh.GitObject{SHA: gh.Ptr(newOID)},
	}, true); err != nil {
		return "", 0, fmt.Errorf("updating heads/%s to signed commit %s: %w", head, newOID, err)
	}
	return newOID, len(comparison.Commits), nil
}

// signedFileChanges is the fileChanges argument of createCommitOnBranch.
type signedFileChanges struct {
	Additions []signedFileAddition `json:"additions,omitempty"`
	Deletions []signedFileDeletion `json:"deletions,omitempty"`
}

type signedFileAddition struct {
	Path     string `json:"path"`
	Contents string `json:"contents"` // base64
}

type signedFileDeletion struct {
	Path string `json:"path"`
}

// collectSignedFileChanges turns the compare file list into the mutation's
// additions and deletions, fetching each surviving file's bytes at headSHA.
// It refuses (errSignedCommitSkip) anything the mutation cannot express: a
// changed path whose tree entry is not a regular, non-executable blob, a
// truncated tree listing (the mode check would be blind), or a change larger
// than signedCommitMaxBytes.
func (c *Client) collectSignedFileChanges(ctx context.Context, owner, repo, headSHA string, files []*gh.CommitFile) (signedFileChanges, error) {
	tree, _, err := c.client.Git.GetTree(ctx, owner, repo, headSHA, true)
	if err != nil {
		return signedFileChanges{}, fmt.Errorf("reading tree %s: %w", headSHA[:7], err)
	}
	if tree.GetTruncated() {
		return signedFileChanges{}, fmt.Errorf("%w: tree %s is too large for GitHub to list, so file modes cannot be checked", errSignedCommitSkip, headSHA[:7])
	}
	entries := make(map[string]*gh.TreeEntry, len(tree.Entries))
	for _, e := range tree.Entries {
		if e != nil {
			entries[e.GetPath()] = e
		}
	}

	var out signedFileChanges
	var total int
	for _, f := range files {
		if f == nil {
			continue
		}
		path := f.GetFilename()
		switch f.GetStatus() {
		case "removed":
			out.Deletions = append(out.Deletions, signedFileDeletion{Path: path})
			continue
		case "renamed":
			if prev := f.GetPreviousFilename(); prev != "" {
				out.Deletions = append(out.Deletions, signedFileDeletion{Path: prev})
			}
		case "added", "modified", "changed", "copied":
			// surviving file: added below
		default:
			return signedFileChanges{}, fmt.Errorf("%w: %s has compare status %q, which this rewrite does not handle", errSignedCommitSkip, path, f.GetStatus())
		}
		entry, ok := entries[path]
		if !ok {
			return signedFileChanges{}, fmt.Errorf("%w: %s is in the diff but not in tree %s", errSignedCommitSkip, path, headSHA[:7])
		}
		if entry.GetType() != "blob" || entry.GetMode() != "100644" {
			return signedFileChanges{}, fmt.Errorf("%w: %s is %s mode %s; createCommitOnBranch can only express regular files", errSignedCommitSkip, path, entry.GetType(), entry.GetMode())
		}
		raw, _, err := c.client.Git.GetBlobRaw(ctx, owner, repo, entry.GetSHA())
		if err != nil {
			return signedFileChanges{}, fmt.Errorf("reading blob for %s: %w", path, err)
		}
		total += len(raw)
		if total > signedCommitMaxBytes {
			return signedFileChanges{}, fmt.Errorf("%w: the change exceeds %d bytes, too large for one createCommitOnBranch request", errSignedCommitSkip, signedCommitMaxBytes)
		}
		out.Additions = append(out.Additions, signedFileAddition{Path: path, Contents: base64.StdEncoding.EncodeToString(raw)})
	}
	if len(out.Additions) == 0 && len(out.Deletions) == 0 {
		return signedFileChanges{}, fmt.Errorf("%w: no file changes to commit", errSignedCommitSkip)
	}
	return out, nil
}

// signedCommitMessage folds the agents' commit messages into the one signed
// commit's headline and body. The oldest commit's subject is the headline;
// its body, then every later commit's full message, form the body — so
// nothing the agent wrote (issue references, DCO sign-offs) is lost, and a
// single-commit branch reads exactly as the agent committed it.
//
// Every Signed-off-by trailer is passed through signedTrailerLine on the way
// in, so the one address the DCO validators reject (#6251) never reaches the
// signed commit's message even when an agent's pane still carries it.
func signedCommitMessage(commits []*gh.RepositoryCommit) (headline, body string) {
	var parts []string
	dropToolSignoffs := branchKeepsSignoffWithoutTools(commits)
	for i, rc := range commits {
		// AI tool attribution never reaches the signed commit
		// (hivecommons/hive#20620), the same as the squash body, and neither
		// does a tool's Signed-off-by beside a real one (hivecommons/hive#26730).
		msg := commitMessageWithoutAITrailers(rc, dropToolSignoffs, "signed commit")
		msg = signedTrailersBracketFree(strings.TrimSpace(msg))
		if msg == "" {
			continue
		}
		if i == 0 {
			subject, rest, _ := strings.Cut(msg, "\n")
			headline = strings.TrimSpace(subject)
			if rest = strings.TrimSpace(rest); rest != "" {
				parts = append(parts, rest)
			}
			continue
		}
		parts = append(parts, msg)
	}
	if headline == "" {
		headline = "Signed re-author of agent commits"
	}
	return headline, strings.Join(parts, "\n\n")
}

// The DCO trailer the signed commit carries (#6251, #6254, #6276).
//
// createCommitOnBranch takes no author or committer: GitHub stamps the
// authenticated App's own bot account on the commit, "<slug>[bot]
// <id+slug[bot]@users.noreply.github.com>". That address is GitHub's, we never
// write it, and it is harmless there — probot-dco exempts a commit whose
// GitHub author resolves to a Bot account before it looks at any email, and
// Prow's dco plugin only asks that a Signed-off-by line be present.
//
// What #6123 DOES write is the message, and the agents' Signed-off-by trailers
// go into it verbatim. An agent whose pane identity predates #6276 signs off
// as "<slug>[bot] <<slug>[bot]@users.noreply.github.com>", the bracketed form
// probot-dco rejects outright as "not a valid email address" when it does
// validate (a git-authored commit that GitHub cannot resolve to the bot, as on
// hivecommons/hive#6164). #6276 fixed the pane identity in entrypoint.sh so
// git commit -s writes "<slug>@HIVE_GIT_BOT_EMAIL_DOMAIN"; this file applies
// the same rule to the trailers it copies, so the signed commit's message is
// bracket-free whatever the pane wrote — a stale image, or a branch of the
// tree that has not received #6276 yet, cannot reintroduce #6251 through it.
const (
	// signedTrailerDomainEnv names the domain of the bracket-free bot address,
	// the same knob entrypoint.sh honours for the pane identity.
	signedTrailerDomainEnv = "HIVE_GIT_BOT_EMAIL_DOMAIN"
	// signedTrailerDomainDefault matches entrypoint.sh's default so a hive that
	// sets nothing signs off and re-authors with one and the same address.
	signedTrailerDomainDefault = "hive.kubestellar.io"
	// signedTrailerBotSuffix is the GitHub bot-login suffix whose presence in
	// a local-part makes the address invalid to probot-dco's validator.
	signedTrailerBotSuffix = "[bot]"
	// signedTrailerNoreplyDomain is the domain GitHub attributes bot logins to.
	signedTrailerNoreplyDomain = "users.noreply.github.com"
)

var (
	// signedTrailerLineRE matches one Signed-off-by trailer line, capturing
	// the name and the address (probot-dco's own trailer regex, anchored the
	// same way).
	signedTrailerLineRE = regexp.MustCompile(`(?mi)^(Signed-off-by: )(.*) <(.*)>[ \t]*$`)
	// signedTrailerDomainRE is the hostname shape entrypoint.sh accepts for
	// HIVE_GIT_BOT_EMAIL_DOMAIN; anything else falls back to the default.
	signedTrailerDomainRE = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
)

// signedTrailerDomain is the domain a bracket-free bot address is minted
// under: HIVE_GIT_BOT_EMAIL_DOMAIN when it is a plain hostname, else the
// default — the exact rule hive_git_bot_identity applies in entrypoint.sh.
func signedTrailerDomain() string {
	if d := strings.TrimSpace(os.Getenv(signedTrailerDomainEnv)); d != "" && signedTrailerDomainRE.MatchString(d) {
		return d
	}
	return signedTrailerDomainDefault
}

// signedTrailerEmail returns the address a Signed-off-by trailer should carry
// in the signed commit. A GitHub bot address — "<slug>[bot]@users.noreply.
// github.com", with or without GitHub's "<id>+" prefix — becomes the
// bracket-free "<slug>@<domain>" #6276 gives the pane identity. Any other
// address is returned unchanged: it is the agent's own sign-off and not ours
// to rewrite.
func signedTrailerEmail(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || !strings.EqualFold(domain, signedTrailerNoreplyDomain) || !strings.HasSuffix(local, signedTrailerBotSuffix) {
		return email
	}
	slug := strings.TrimSuffix(local, signedTrailerBotSuffix)
	if _, rest, hasID := strings.Cut(slug, "+"); hasID {
		slug = rest
	}
	if slug == "" {
		return email
	}
	return slug + "@" + signedTrailerDomain()
}

// BotSignedOffByTrailer returns the DCO trailer for a commit the App authors
// itself through the API: the App login as the name and the bracket-free
// address signedTrailerEmail derives from its noreply form (#6276).
func BotSignedOffByTrailer(login string) string {
	login = strings.TrimSpace(login)
	return "Signed-off-by: " + login + " <" + signedTrailerEmail(login+"@"+signedTrailerNoreplyDomain) + ">"
}

// ensureSignedOffBy appends the App's own DCO trailer to a signed commit's
// body when none of the folded agent commits carried one. The commit is
// authored by the App bot, so an unsigned body would publish a hive-authored
// commit without sign-off (hivecommons/hive#16619); the trailer is the one
// BotSignedOffByTrailer derives, or nothing when the App login is unknown.
func ensureSignedOffBy(body, appLogin string) string {
	if strings.TrimSpace(appLogin) == "" || signedTrailerLineRE.MatchString(body) {
		return body
	}
	trailer := BotSignedOffByTrailer(appLogin)
	if strings.TrimSpace(body) == "" {
		return trailer
	}
	return strings.TrimRight(body, "\n") + "\n\n" + trailer
}

// signedTrailersBracketFree rewrites every Signed-off-by line in msg through
// signedTrailerEmail, leaving the rest of the message byte-for-byte intact.
func signedTrailersBracketFree(msg string) string {
	return signedTrailerLineRE.ReplaceAllStringFunc(msg, func(line string) string {
		m := signedTrailerLineRE.FindStringSubmatch(line)
		if m == nil {
			return line
		}
		return m[1] + m[2] + " <" + signedTrailerEmail(m[3]) + ">"
	})
}

// createCommitOnBranch runs the mutation and returns the new commit's oid.
// The request is a plain JSON POST to the GraphQL endpoint over the client's
// own (App-authenticated) transport — the REST client's BaseURL tells us which
// GraphQL endpoint pairs with it, for github.com, GHE, and the test server.
func (c *Client) createCommitOnBranch(ctx context.Context, nameWithOwner, branch, expectedHeadOID, headline, body string, changes signedFileChanges) (string, error) {
	const mutation = `mutation($input: CreateCommitOnBranchInput!) {
  createCommitOnBranch(input: $input) { commit { oid } }
}`
	headline, body = prosefilter.SanitizeTitle(headline), prosefilter.Sanitize(body)
	message := map[string]string{"headline": headline}
	if body != "" {
		message["body"] = body
	}
	payload := map[string]any{
		"query": mutation,
		"variables": map[string]any{
			"input": map[string]any{
				"branch":          map[string]string{"repositoryNameWithOwner": nameWithOwner, "branchName": branch},
				"expectedHeadOid": expectedHeadOID,
				"message":         message,
				"fileChanges":     changes,
			},
		},
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, graphQLEndpoint(c.client.BaseURL), bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.client.Client().Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode/100 != 2 {
		return "", &signedGraphQLError{status: resp.StatusCode, body: strings.TrimSpace(string(respBody))}
	}
	var parsed struct {
		Data struct {
			CreateCommitOnBranch struct {
				Commit struct {
					OID string `json:"oid"`
				} `json:"commit"`
			} `json:"createCommitOnBranch"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return "", fmt.Errorf("graphql response: %w", err)
	}
	if len(parsed.Errors) > 0 {
		msgs := make([]string, 0, len(parsed.Errors))
		for _, e := range parsed.Errors {
			msgs = append(msgs, e.Message)
		}
		return "", fmt.Errorf("graphql: %s", strings.Join(msgs, "; "))
	}
	if parsed.Data.CreateCommitOnBranch.Commit.OID == "" {
		return "", errors.New("graphql: createCommitOnBranch returned no commit oid")
	}
	return parsed.Data.CreateCommitOnBranch.Commit.OID, nil
}
