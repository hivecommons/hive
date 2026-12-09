package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// ReviewThreadsPath is the pre-kick artifact listing every unresolved
// external-review-bot thread on an open hive-mediated PR (isHiveMediatedPR;
// hivecommons/hive#7360, #7638). The scheduler reads it to prepend a
// fix-before-new block to the kick of the agent that opened each PR, the
// same way ci-failing.json drives the red-CI block. It is a var only so tests
// can redirect it.
var ReviewThreadsPath = "/var/run/hive-metrics/review-threads.json"

// ReviewThreadsReport is the JSON shape of ReviewThreadsPath.
type ReviewThreadsReport struct {
	GeneratedAt string `json:"generated_at"`
	// Enabled is false when classification.review_bots names no login — the
	// file is still written (empty) so a consumer can tell "off" from "stale".
	Enabled      bool             `json:"enabled"`
	TotalThreads int              `json:"total_threads"`
	PRs          []ReviewThreadPR `json:"prs"`
}

// ReviewThreadPR is one open hive-mediated PR that has (or had) review-bot
// threads. Threads holds only the ones still needing a hive pass; a PR whose
// bot threads are all resolved or already at the attempt cap is listed with
// zero threads so the file shows the reconciler has nothing left to do there.
type ReviewThreadPR struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Title   string `json:"title,omitempty"`
	HeadRef string `json:"head_ref"`
	// Agent is the hive agent whose relay request opened this PR (from the
	// audit trail, resolved by the caller). Empty means unattributed; the kick
	// builder defaults it to scanner, exactly as it does for ci-failing.json.
	// A PR opened on a person's credentials has no App-bot audit entry, so it
	// lands here empty and reaches the scanner that way (#7638).
	Agent string `json:"agent,omitempty"`
	// Escalated marks a PR handed to a human (needs-human). The kick builder
	// never lists escalated PRs, same as the red-CI block.
	Escalated bool `json:"escalated,omitempty"`
	// HumanOpened is true when this PR is here only because
	// review.fix_human_prs is on (hivecommons/hive#9361): neither the author
	// nor the `— hive:` trailer says the hive is answerable for it. The kick
	// builder tells the agent never to push to these (hivecommons/hive#12897)
	// and forces resolve_after_fix off for them regardless of the global
	// setting — an agent may reply with a suggested fix, but per #9361's
	// open question, a person decides whether the thread is actually closed,
	// since the bot's finding may be disputing a deliberate decision the PR's
	// own author made.
	HumanOpened bool           `json:"human_opened,omitempty"`
	Threads     []ReviewThread `json:"threads"`
	// ExcludedByPriority counts otherwise actionable threads left for humans.
	ExcludedByPriority int `json:"excluded_by_priority"`
}

// ReviewThread is one unresolved, non-outdated inline thread whose first
// comment is from a configured review bot and that has fewer than
// max_attempts_per_thread replies from the hive.
type ReviewThread struct {
	ThreadID string `json:"thread_id"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Author   string `json:"author"`
	Body     string `json:"body"`
	// CommentID is the first comment's REST id, for callers that prefer the
	// REST reply endpoint over the GraphQL thread mutation.
	CommentID int64 `json:"comment_id,omitempty"`
	// HiveReplies is how many replies in the thread are already from the
	// hive — the attempt counter. Always < max_attempts_per_thread here.
	HiveReplies int `json:"hive_replies"`
}

// reviewThreadBodyRunes bounds the body excerpt stored per thread. The kick
// builder truncates again for the prompt; this bound keeps the artifact
// itself from ballooning on a chatty bot.
const reviewThreadBodyRunes = 1000

// rawReviewThread is the GraphQL projection of one pullRequest.reviewThreads
// node. It is the input to filterReviewThreads, which is what the unit tests
// exercise; the network fetch just fills it in.
type rawReviewThread struct {
	ID         string `json:"id"`
	IsResolved bool   `json:"isResolved"`
	IsOutdated bool   `json:"isOutdated"`
	Path       string `json:"path"`
	Line       *int   `json:"line"`
	Comments   struct {
		// TotalCount is how many comments the thread holds; more than
		// len(Nodes) means the query's first page did not read them all.
		// Zero when a query did not ask for it.
		TotalCount int                `json:"totalCount"`
		Nodes      []rawReviewComment `json:"nodes"`
	} `json:"comments"`
}

type rawReviewComment struct {
	Author struct {
		Login string `json:"login"`
		// Typename is the GraphQL actor type (Bot, User, …): GraphQL names
		// an App's bot without the REST "[bot]" suffix, so the hive's own
		// threads are recognised by type plus login (isOwnThreadAuthor).
		Typename string `json:"__typename"`
	} `json:"author"`
	Body       string `json:"body"`
	DatabaseID int64  `json:"databaseId"`
	// CreatedAt is when the comment was written; zero when a query did not
	// ask for it.
	CreatedAt time.Time `json:"createdAt"`
	// PublishedAt is when the comment became visible. A reply drafted
	// inside a pending review is created before it is published. Zero when
	// a query did not ask for it or GitHub reports none.
	PublishedAt time.Time `json:"publishedAt"`
	// OriginalCommit is the commit the comment was made on. Its OID is
	// empty when a query did not ask for it or GitHub no longer names it.
	OriginalCommit struct {
		OID string `json:"oid"`
	} `json:"originalCommit"`
}

// SetReviewBots installs classification.review_bots. Nil-receiver safe and
// guarded like the other config-reload setters: the monitor and the
// review-request watcher read it from their own goroutines.
func (c *Client) SetReviewBots(rb config.ReviewBotsConfig) {
	if c == nil {
		return
	}
	c.reviewBotsMu.Lock()
	defer c.reviewBotsMu.Unlock()
	c.reviewBots = rb
}

func (c *Client) getReviewBots() config.ReviewBotsConfig {
	c.reviewBotsMu.RLock()
	defer c.reviewBotsMu.RUnlock()
	return c.reviewBots
}

// SetFixHumanPRs installs review.fix_human_prs. Nil-receiver safe and guarded
// like SetReviewBots: config reload and the monitor read it from different
// goroutines. See the fixHumanPRs field doc (hivecommons/hive#9361).
func (c *Client) SetFixHumanPRs(enabled bool) {
	if c == nil {
		return
	}
	c.fixHumanPRsMu.Lock()
	defer c.fixHumanPRsMu.Unlock()
	c.fixHumanPRs = enabled
}

func (c *Client) getFixHumanPRs() bool {
	if c == nil {
		return false
	}
	c.fixHumanPRsMu.RLock()
	defer c.fixHumanPRsMu.RUnlock()
	return c.fixHumanPRs
}

// isHiveLogin reports whether login is one of this hive's own accounts: the
// App bot, or project.ai_author when configured. It is the "hive-authored"
// test for PRs; the per-thread attempt counter uses isHiveReviewLogin, which
// also counts the reviewer App's replies.
func (c *Client) isHiveLogin(login string) bool {
	login = strings.TrimSpace(login)
	if login == "" {
		return false
	}
	if c.appBotLogin != "" && strings.EqualFold(login, c.appBotLogin) {
		return true
	}
	return c.getHiveIdentity().Matches(login)
}

// filterReviewThreads applies the #7360 thread filter to one PR's threads:
// keep a thread only when it is unresolved, not outdated, its FIRST comment
// is from a configured review bot, and it has fewer than maxAttempts replies
// from the hive (isHive). Human-opened threads never pass — that is the
// property the watcher's guard re-checks server-side, so an agent cannot be
// prompted into a human's conversation even by a wrong kick.
func filterReviewThreads(threads []rawReviewThread, bots config.ReviewBotsConfig, isHive func(string) bool) []ReviewThread {
	out, _ := filterReviewThreadsWithPriorityCount(threads, bots, isHive)
	return out
}

func filterReviewThreadsWithPriorityCount(threads []rawReviewThread, bots config.ReviewBotsConfig, isHive func(string) bool) ([]ReviewThread, int) {
	if !bots.Enabled() {
		return nil, 0
	}
	maxAttempts := bots.MaxAttempts()
	var out []ReviewThread
	excluded := 0
	for _, t := range threads {
		if t.IsResolved || t.IsOutdated || len(t.Comments.Nodes) == 0 {
			continue
		}
		first := t.Comments.Nodes[0]
		if !bots.IsBot(first.Author.Login) {
			continue
		}
		replies := 0
		for _, cmt := range t.Comments.Nodes[1:] {
			if isHive != nil && isHive(cmt.Author.Login) {
				replies++
			}
		}
		if replies >= maxAttempts {
			continue
		}
		if !bots.IncludesPriority(first.Body) {
			excluded++
			continue
		}
		body := strings.TrimSpace(first.Body)
		if runes := []rune(body); len(runes) > reviewThreadBodyRunes {
			body = string(runes[:reviewThreadBodyRunes]) + "…"
		}
		line := 0
		if t.Line != nil {
			line = *t.Line
		}
		out = append(out, ReviewThread{
			ThreadID:    t.ID,
			Path:        t.Path,
			Line:        line,
			Author:      first.Author.Login,
			Body:        body,
			CommentID:   first.DatabaseID,
			HiveReplies: replies,
		})
	}
	return out, excluded
}

// hasBlockedLabel reports whether the PR carries the "blocked" label
// (case-insensitive), the exclusion bin/enumerate-actionable.sh applies to
// PRs in addition to hold and do-not-merge.
func hasBlockedLabel(labels []string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), "blocked") {
			return true
		}
	}
	return false
}

// hasBotThread reports whether any thread (resolved or not) was opened by a
// configured bot — the "this PR is one the reconciler cares about" test that
// decides whether a PR is listed at all.
func hasBotThread(threads []rawReviewThread, bots config.ReviewBotsConfig) bool {
	for _, t := range threads {
		if len(t.Comments.Nodes) > 0 && bots.IsBot(t.Comments.Nodes[0].Author.Login) {
			return true
		}
	}
	return false
}

// reviewThreadsQuery is the per-PR GraphQL query. comments(first: 50) — not
// the sketch's 10 — so a thread the hive has already replied in a few times
// still shows every hive reply to the attempt counter. The PR's author and
// head commit, each comment's times and commit and the thread's comment
// count are for the hive's own threads (review_own_threads.go): whose reply
// a reply is, whether the hive approved a later head after it, and whether
// every reply was read.
const reviewThreadsQuery = `query($owner: String!, $repo: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      headRefName headRefOid
      author { __typename login }
      reviewThreads(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          id isResolved isOutdated path line
          comments(first: 50) { totalCount nodes { author { __typename login } body databaseId createdAt publishedAt originalCommit { oid } } }
        }
      }
    }
  }
}`

// reviewThreadsRead is one read of a PR's review threads with the PR facts
// the same query returns.
type reviewThreadsRead struct {
	HeadRef string
	// HeadSHA is the PR's head commit when the threads were read.
	HeadSHA string
	// AuthorLogin and AuthorType are the PR author's login and GraphQL actor
	// type (User, Bot, …), spelled the way a thread comment's author is.
	AuthorLogin string
	AuthorType  string
	Threads     []rawReviewThread
}

// errReviewThreadsPRGone marks a PR the thread query can no longer see: it was
// closed, merged and deleted, or its repository dropped out of what the
// installation can read, between the enumeration that produced the actionable
// list and this pass. Nothing is left to reconcile, so this is an expected
// condition, not a fetch failure (hivecommons/hive#21087).
var errReviewThreadsPRGone = errors.New("pull request no longer visible")

// reviewThreadsPRGone reports whether err says the PR itself is gone rather
// than the fetch failing. GraphQL answers a PR it cannot resolve with a
// NOT_FOUND error (or a null pullRequest, which fetchReviewThreads wraps in
// errReviewThreadsPRGone). A stale enumeration is the common cause; logging it
// at WARN once per PR per pass made a single closed PR (or a repository the
// installation lost) file as a repeated unclassified error.
func reviewThreadsPRGone(err error) bool {
	return errors.Is(err, errReviewThreadsPRGone) || isGraphQLNotFound(err)
}

// fetchReviewThreads returns every review thread on owner/repo#number plus
// the PR's head ref, following reviewThreads pagination.
func (c *Client) fetchReviewThreads(ctx context.Context, owner, repo string, number int) (headRef string, threads []rawReviewThread, err error) {
	read, err := c.readReviewThreads(ctx, owner, repo, number)
	if err != nil {
		return "", nil, err
	}
	return read.HeadRef, read.Threads, nil
}

// readReviewThreads is fetchReviewThreads with the PR's author and head
// commit.
func (c *Client) readReviewThreads(ctx context.Context, owner, repo string, number int) (reviewThreadsRead, error) {
	var read reviewThreadsRead
	var after *string
	for {
		vars := map[string]any{"owner": owner, "repo": repo, "number": number}
		if after != nil {
			vars["after"] = *after
		}
		var data struct {
			Repository struct {
				PullRequest *struct {
					HeadRefName string `json:"headRefName"`
					HeadRefOid  string `json:"headRefOid"`
					Author      struct {
						Login    string `json:"login"`
						Typename string `json:"__typename"`
					} `json:"author"`
					ReviewThreads struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []rawReviewThread `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.graphQL(ctx, reviewThreadsQuery, vars, &data); err != nil {
			return reviewThreadsRead{}, err
		}
		pr := data.Repository.PullRequest
		if pr == nil {
			return reviewThreadsRead{}, fmt.Errorf("%s/%s#%d: %w", owner, repo, number, errReviewThreadsPRGone)
		}
		read.HeadRef, read.HeadSHA = pr.HeadRefName, pr.HeadRefOid
		read.AuthorLogin, read.AuthorType = pr.Author.Login, pr.Author.Typename
		read.Threads = append(read.Threads, pr.ReviewThreads.Nodes...)
		if !pr.ReviewThreads.PageInfo.HasNextPage || pr.ReviewThreads.PageInfo.EndCursor == "" {
			return read, nil
		}
		cursor := pr.ReviewThreads.PageInfo.EndCursor
		after = &cursor
	}
}

// isHiveMediatedPR is the "this PR is the hive's to follow up on" test for the
// review-thread reconciler. Either signal suffices:
//
//  1. the author is a hive login (App bot or project.ai_author) — the PRs the
//     PR-request watcher opens; or
//  2. the body carries the `— hive:` attribution trailer — the PRs a hive
//     agent opened on a PERSON's credentials (a contributor relay, or an
//     operator running agents under their own GitHub auth). GitHub shows the
//     person as author, so rule 1 alone dropped every one of them before the
//     thread query ran (hivecommons/hive#7638) — and those are precisely the
//     PRs external review bots review, since Codex skips bot authors.
//
// The trailer is the same rule the task-list sweep (isHiveFiledIssue) uses to
// decide an issue is the hive's to close. It is spoofable — a person can paste
// a `— hive:` line into a hand-written PR — and that is accepted here as it was
// there: the consequence is bounded to the hive replying in and resolving
// threads a CONFIGURED REVIEW BOT opened on that PR (the watcher-side guard
// still refuses a human's thread, and still keys on the thread's first
// author, not the PR's), which the PR's own author could do by hand anyway.
// Setting project.ai_author to the person's login is NOT the answer: that
// would make every PR they write by hand hive-authored too.
func (c *Client) isHiveMediatedPR(pr PullRequest) bool {
	// A PR the hive adopted in place (stage 074) is the hive's to push to,
	// so its bot threads are repaired like a hive-authored PR's, not
	// answered with a suggestion.
	return c.isHiveLogin(pr.Author) || pr.HiveAttributed || adoptedByHiveLabel(pr.Labels)
}

// adoptedByHiveLabel reports whether the PR wears stage/074-adopted-by-hive
// (case-insensitive).
func adoptedByHiveLabel(labels []string) bool {
	want := stagelabels.AdoptedByHive.Label()
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// CollectReviewThreads builds the review-threads report for the given open
// PRs. Callers pass the governor's already-enumerated actionable PR list, so
// the hold / do-not-merge / exempt-label and draft exclusions are exactly the
// ones every other kick input already has (fetchPRs applies them). This
// function keeps HIVE-MEDIATED PRs (isHiveMediatedPR: a hive login as author,
// or the attribution trailer in the body) always, and additionally keeps
// every OTHER open PR when review.fix_human_prs is on (hivecommons/hive#9361),
// so their bot threads are not left unanswered. Those PRs are marked
// HumanOpened so the kick builder tells the agent to answer with a
// suggestion instead of pushing (a hive-signed commit fails the squash
// sign-off gate, hivecommons/hive#12897) and forces resolve_after_fix off for
// them regardless of the global setting. Either way
// this skips the GraphQL round trip entirely when review_bots is off. A PR
// whose thread fetch fails is logged and omitted (omission means "no attempt
// this pass", the safe direction); it is not an error for the report as a
// whole. A PR that is simply gone (closed/deleted since enumeration, or its
// repo no longer visible) is skipped without a WARN, and a 401 stops the pass
// after the first WARN because every later PR would fail identically
// (hivecommons/hive#21087).
func (c *Client) CollectReviewThreads(ctx context.Context, prs []PullRequest, now time.Time) ReviewThreadsReport {
	report := ReviewThreadsReport{GeneratedAt: now.UTC().Format(time.RFC3339), PRs: []ReviewThreadPR{}}
	if c == nil {
		return report
	}
	bots := c.getReviewBots()
	report.Enabled = bots.Enabled()
	if !report.Enabled {
		return report
	}
	fixHumanPRs := c.getFixHumanPRs()
	for _, pr := range prs {
		mediated := c.isHiveMediatedPR(pr)
		if pr.Draft || (!mediated && !fixHumanPRs) {
			continue
		}
		if _, carried := c.CarriedIn(pr.Repo, pr.Number, pr.HeadSHA); carried {
			// Carried by an open stack PR (hivecommons/hive#22615): fixes
			// land on the stack, so the constituent's threads wait for it.
			continue
		}
		if isHeld(pr.Labels) || c.isExempt(pr.Labels) || hasBlockedLabel(pr.Labels) {
			// hold / do-not-merge / exempt: defense in depth, fetchPRs already
			// dropped these. "blocked" is enumerate-actionable.sh's extra PR
			// exclusion (#7360 asks for the same set), which the Go
			// enumerator does not apply, so it is checked here.
			continue
		}
		owner, repoName := c.splitRepo(pr.Repo)
		headRef, raw, err := c.fetchReviewThreads(ctx, owner, repoName, pr.Number)
		if err != nil {
			if reviewThreadsPRGone(err) {
				// A PR that left the open list between enumeration and this
				// pass (closed/deleted, or its repo no longer visible to the
				// installation) has nothing to reconcile. Keep it out of the
				// fleet feed instead of filing a closed PR as a defect.
				if c.logger != nil {
					c.logger.Debug("review-thread monitor: PR no longer visible, skipped",
						"repo", pr.Repo, "number", pr.Number, "error", err)
				}
				continue
			}
			c.warn("review-thread monitor: thread fetch failed, PR skipped this pass",
				"repo", pr.Repo, "number", pr.Number, "error", err)
			if isRateLimitErr(err) {
				c.refreshRateLimitCache(ctx)
				break // the rest of the pass would only burn budget
			}
			if githubStatusError(err, http.StatusUnauthorized) {
				// GitHub rejected the credential, so every remaining PR would
				// get the same 401 and log the same WARN. One pass over a
				// revoked token used to stamp one observation per open PR
				// (hivecommons/hive#21087); the single WARN above still lands
				// under github_credentials_rejected.
				break
			}
			continue
		}
		if !hasBotThread(raw, bots) {
			continue
		}
		threads, excluded := filterReviewThreadsWithPriorityCount(raw, bots, c.isHiveReviewLogin)
		if threads == nil {
			threads = []ReviewThread{}
		}
		report.PRs = append(report.PRs, ReviewThreadPR{
			Repo:               owner + "/" + repoName,
			Number:             pr.Number,
			Title:              pr.Title,
			HeadRef:            headRef,
			HumanOpened:        !mediated,
			Threads:            threads,
			ExcludedByPriority: excluded,
		})
		report.TotalThreads += len(threads)
	}
	sort.SliceStable(report.PRs, func(i, j int) bool {
		if report.PRs[i].Repo != report.PRs[j].Repo {
			return report.PRs[i].Repo < report.PRs[j].Repo
		}
		return report.PRs[i].Number < report.PRs[j].Number
	})
	return report
}

// WriteReviewThreadsReport writes the report atomically to path ("" =
// ReviewThreadsPath). Written even when empty: the scheduler treats a
// missing file as "nothing to do", but an operator reading the directory
// should be able to see the reconciler ran.
func WriteReviewThreadsReport(path string, report ReviewThreadsReport) error {
	if path == "" {
		path = ReviewThreadsPath
	}
	if report.PRs == nil {
		report.PRs = []ReviewThreadPR{}
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeRequestFile(path, data)
}

// ReadReviewThreadsReport reads a report written by WriteReviewThreadsReport.
func ReadReviewThreadsReport(path string) (ReviewThreadsReport, error) {
	if path == "" {
		path = ReviewThreadsPath
	}
	var report ReviewThreadsReport
	data, err := os.ReadFile(path)
	if err != nil {
		return report, err
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return report, err
	}
	return report, nil
}

// reviewThreadNode is the guard's re-fetch of one thread by node id: the
// facts the review-request watcher must re-verify server-side before it
// replies in or resolves a thread on an agent's behalf.
type reviewThreadNode struct {
	ID          string
	IsResolved  bool
	FirstAuthor string
	HiveReplies int
	Repo        string // "owner/name"
	Number      int
}

const reviewThreadNodeQuery = `query($id: ID!) {
  node(id: $id) {
    ... on PullRequestReviewThread {
      id isResolved
      comments(first: 50) { nodes { author { login } } }
      pullRequest { number repository { nameWithOwner } }
    }
  }
}`

// fetchReviewThreadNode re-reads a thread by id. A nil node with a nil error
// means the id resolved to nothing this token can see (or to a node of
// another type).
func (c *Client) fetchReviewThreadNode(ctx context.Context, threadID string) (*reviewThreadNode, error) {
	var data struct {
		Node *struct {
			ID         string `json:"id"`
			IsResolved bool   `json:"isResolved"`
			Comments   struct {
				Nodes []rawReviewComment `json:"nodes"`
			} `json:"comments"`
			PullRequest *struct {
				Number     int `json:"number"`
				Repository struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"pullRequest"`
		} `json:"node"`
	}
	if err := c.graphQL(ctx, reviewThreadNodeQuery, map[string]any{"id": threadID}, &data); err != nil {
		if isGraphQLNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	n := data.Node
	if n == nil || n.ID == "" {
		return nil, nil
	}
	out := &reviewThreadNode{ID: n.ID, IsResolved: n.IsResolved}
	if len(n.Comments.Nodes) > 0 {
		out.FirstAuthor = n.Comments.Nodes[0].Author.Login
		for _, cmt := range n.Comments.Nodes[1:] {
			if c.isHiveReviewLogin(cmt.Author.Login) {
				out.HiveReplies++
			}
		}
	}
	if n.PullRequest != nil {
		out.Number = n.PullRequest.Number
		out.Repo = n.PullRequest.Repository.NameWithOwner
	}
	return out, nil
}

// resolveReviewThread runs the resolveReviewThread mutation.
func (c *Client) resolveReviewThread(ctx context.Context, threadID string) error {
	const q = `mutation($id: ID!) {
  resolveReviewThread(input: {threadId: $id}) { thread { id isResolved } }
}`
	var data struct {
		ResolveReviewThread struct {
			Thread struct {
				IsResolved bool `json:"isResolved"`
			} `json:"thread"`
		} `json:"resolveReviewThread"`
	}
	if err := c.graphQL(ctx, q, map[string]any{"id": threadID}, &data); err != nil {
		return err
	}
	if !data.ResolveReviewThread.Thread.IsResolved {
		return fmt.Errorf("resolveReviewThread: thread %s still unresolved after mutation", threadID)
	}
	return nil
}

// replyToReviewThread runs the addPullRequestReviewThreadReply mutation.
// asReviewer posts it as the reviewer App when one is usable (#20562): only
// the review relay's thread replies ask for that. Without a reviewer identity,
// and for every other caller, the author App posts as before.
func (c *Client) replyToReviewThread(ctx context.Context, threadID, body string, asReviewer bool) error {
	const q = `mutation($id: ID!, $body: String!) {
  addPullRequestReviewThreadReply(input: {pullRequestReviewThreadId: $id, body: $body}) { comment { id } }
}`
	vars := map[string]any{"id": threadID, "body": body}
	if cl, _, ok := c.postingReviewer(); ok && asReviewer {
		return graphQLWith(ctx, cl, q, vars, nil)
	}
	return c.graphQL(ctx, q, vars, nil)
}
