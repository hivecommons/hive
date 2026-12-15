package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// Operator-run backlog close for the clanker-requested policy
// (hivecommons/hive#23935). For a repository whose effective action is park or
// close, an operator can close the PRs the policy parked, after seeing the
// list and confirming it. The run excludes released, relay, automation and
// now-approved PRs, re-checks each PR at the moment it closes, runs in batches
// behind new PRs, and is recorded as the operator's action. Backlog closes do
// not count against the hourly safety limit.

// ClankerBacklogBatch bounds how many PRs one poll closes from the backlog, so
// new PRs waiting to be handled are never starved.
const ClankerBacklogBatch = 10

// ClankerBacklogItem is one PR the backlog close would close.
type ClankerBacklogItem struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	AuthorLogin string `json:"authorLogin"`
	AuthorID    int64  `json:"authorId"`
}

type clankerBacklogQueue struct {
	numbers []int
	actor   string
}

// ClankerBacklogFingerprint is a stable identity for one previewed list: the
// sorted PR numbers. A confirmation is refused when it differs.
func ClankerBacklogFingerprint(items []ClankerBacklogItem) string {
	numbers := make([]int, 0, len(items))
	for _, it := range items {
		numbers = append(numbers, it.Number)
	}
	sort.Ints(numbers)
	h := sha256.New()
	for _, n := range numbers {
		h.Write([]byte(strconv.Itoa(n)))
		h.Write([]byte(","))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// clankerBacklogEnabled reports whether the backlog action is offered for the
// repository: only park and close repositories have a backlog to close.
func clankerBacklogEnabled(p config.ClankerPolicy) bool {
	return p.Action == config.ClankerActionPark || p.Action == config.ClankerActionClose
}

// ListClankerBacklog returns the PRs a backlog close would close: open PRs
// carrying the policy label that are still eligible. It is read-only.
func (c *Client) ListClankerBacklog(ctx context.Context, repo string) ([]ClankerBacklogItem, error) {
	if c == nil || c.client == nil {
		return nil, fmt.Errorf("no github client")
	}
	p := c.clankerPolicyForRepo(repo)
	if !clankerBacklogEnabled(p) || p.Label == "" {
		return nil, fmt.Errorf("the backlog action is not offered for %s", repo)
	}
	owner, name := c.splitRepo(repo)
	opts := &gh.IssueListByRepoOptions{State: "open", Labels: []string{p.Label}, ListOptions: gh.ListOptions{PerPage: 100}}
	var items []ClankerBacklogItem
	for {
		issues, resp, err := c.client.Issues.ListByRepo(WithRESTCaller(ctx, "hive:clanker_backlog"), owner, name, opts)
		if err != nil {
			return nil, fmt.Errorf("listing labelled PRs for %s: %w", repo, err)
		}
		for _, issue := range issues {
			if issue == nil || issue.PullRequestLinks == nil {
				continue
			}
			pr, ok := c.clankerBacklogEligible(ctx, repo, issue.GetNumber(), p)
			if !ok {
				continue
			}
			items = append(items, ClankerBacklogItem{
				Number:      pr.GetNumber(),
				Title:       pr.GetTitle(),
				AuthorLogin: strings.TrimSpace(pr.GetUser().GetLogin()),
				AuthorID:    pr.GetUser().GetID(),
			})
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Number < items[j].Number })
	return items, nil
}

// clankerBacklogEligible re-reads one PR and answers whether the backlog may
// close it right now: still open, still labelled, not released, not relay, not
// automation, not now approved, and without a close notice already.
func (c *Client) clankerBacklogEligible(ctx context.Context, repo string, number int, p config.ClankerPolicy) (*gh.PullRequest, bool) {
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:clanker_backlog"), owner, name, number)
	if err != nil || pr == nil || !strings.EqualFold(pr.GetState(), "open") {
		return nil, false
	}
	if !c.isHumanAuthor(pr.GetUser()) {
		return nil, false
	}
	login := strings.TrimSpace(pr.GetUser().GetLogin())
	if c.isRelayPR(repo, number, login) {
		return nil, false
	}
	approval, err := c.clankerApprovalFor(repo, login, pr.GetUser().GetID(), strings.TrimSpace(pr.GetAuthorAssociation()))
	if err != nil || approval.Approved {
		return nil, false
	}
	labels := extractPRLabels(pr.Labels)
	if !hasExactLabel(labels, p.Label) {
		return nil, false
	}
	facts, ok, settled := c.gatherClankerFacts(ctx, repo, pr, p, labels, ClankerEventPoll)
	if !ok || settled || facts.HumanLabelRemoval || facts.HasCloseNotice {
		return nil, false
	}
	return pr, true
}

// QueueClankerBacklog stages a confirmed list for the poll to close. It is
// bounded to the list the operator confirmed.
func (c *Client) QueueClankerBacklog(repo string, numbers []int, actor string) {
	if c == nil || len(numbers) == 0 {
		return
	}
	key := c.clankerRepoKey(repo)
	c.reporterTrustMu.Lock()
	if c.clankerBacklog == nil {
		c.clankerBacklog = map[string]*clankerBacklogQueue{}
	}
	c.clankerBacklog[key] = &clankerBacklogQueue{numbers: append([]int(nil), numbers...), actor: strings.TrimSpace(actor)}
	c.reporterTrustMu.Unlock()
}

// processClankerBacklog closes up to ClankerBacklogBatch of a repository's
// queued backlog. The poll calls it after evaluating the open PRs, so new PRs
// are always handled first.
func (c *Client) processClankerBacklog(ctx context.Context, repo string, budget *reporterTrustWaitBudget) {
	if c == nil {
		return
	}
	key := c.clankerRepoKey(repo)
	c.reporterTrustMu.Lock()
	q := c.clankerBacklog[key]
	if q == nil || len(q.numbers) == 0 {
		c.reporterTrustMu.Unlock()
		return
	}
	batch := q.numbers
	if len(batch) > ClankerBacklogBatch {
		batch = batch[:ClankerBacklogBatch]
		q.numbers = append([]int(nil), q.numbers[ClankerBacklogBatch:]...)
	} else {
		delete(c.clankerBacklog, key)
	}
	actor := q.actor
	c.reporterTrustMu.Unlock()

	p := c.clankerPolicyForRepo(repo)
	if !clankerBacklogEnabled(p) || p.Label == "" {
		return
	}
	closed := make([]int, 0, len(batch))
	for _, number := range batch {
		if ctx.Err() != nil {
			break
		}
		pr, ok := c.clankerBacklogEligible(ctx, repo, number, p)
		if !ok {
			continue
		}
		labels := extractPRLabels(pr.Labels)
		facts, ok, settled := c.gatherClankerFacts(ctx, repo, pr, p, labels, ClankerEventPoll)
		if !ok || settled {
			continue
		}
		approval, err := c.clankerApprovalFor(repo, facts.AuthorLogin, facts.AuthorID, facts.Association)
		if err != nil {
			continue
		}
		outcome := ClankerOutcome{Kind: ClankerOutcomeClose, Reasons: approval.Reasons}
		c.closeClankerPR(ctx, repo, pr, labels, budget, p, facts, outcome, false, false, actor)
		closed = append(closed, number)
	}
	if len(closed) > 0 {
		if actor == "" {
			actor = AttributionAgentGovernor
		}
		c.recordWriteAudit(AuditActionClankerRequestedBacklogRun, hiveWriteMeta(),
			WriteTarget{Repo: c.reporterTrustAuditRepo(repo), Number: closed[0]},
			"numbers", intListText(closed), "actor", actor, "at", time.Now().UTC().Format(time.RFC3339))
	}
}

func intListText(numbers []int) string {
	parts := make([]string, 0, len(numbers))
	for _, n := range numbers {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, ",")
}
