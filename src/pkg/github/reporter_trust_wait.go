package github

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

const reporterTrustWaitMarkerPrefix = "<!-- hive:reporter-trust-wait "

// DefaultReporterTrustWaitMaxNotices caps new reporter-trust wait notices per
// governor poll, mirroring DefaultIssueUnparkSweepMaxActions. A bad config or
// newly-enabled public repo must not label/comment an entire backlog at once.
const DefaultReporterTrustWaitMaxNotices = DefaultIssueUnparkSweepMaxActions

type reporterTrustWaitBudget struct {
	remaining int
}

func newReporterTrustWaitBudget() *reporterTrustWaitBudget {
	return &reporterTrustWaitBudget{remaining: DefaultReporterTrustWaitMaxNotices}
}

func (b *reporterTrustWaitBudget) reserve() bool {
	if b == nil {
		return true
	}
	if b.remaining <= 0 {
		return false
	}
	b.remaining--
	return true
}

func reporterTrustWaitMarker(repo, addedLabel string) string {
	if strings.TrimSpace(addedLabel) == "" {
		return fmt.Sprintf("%srepo=%s -->", reporterTrustWaitMarkerPrefix, repo)
	}
	return fmt.Sprintf("%srepo=%s added-label=%s -->", reporterTrustWaitMarkerPrefix, repo, url.QueryEscape(strings.TrimSpace(addedLabel)))
}

func reporterTrustRequiredLabelsForNotice(ra ReporterAdmitter) []string {
	if nc, ok := ra.(ReporterTrustNoticeConfig); ok {
		if labels := trimNonEmpty(nc.ReporterTrustRequiredLabelsForNotice()); len(labels) > 0 {
			return labels
		}
	}
	return []string{"triage/accepted"}
}

func reporterTrustTrustedAssociationsForNotice(ra ReporterAdmitter) []string {
	if nc, ok := ra.(ReporterTrustNoticeConfig); ok {
		if labels := trimNonEmpty(nc.ReporterTrustTrustedAssociationsForNotice()); len(labels) > 0 {
			return labels
		}
	}
	return []string{"OWNER", "MEMBER", "COLLABORATOR"}
}

func reporterTrustAwaitingLabel(ra ReporterAdmitter) string {
	if nc, ok := ra.(ReporterTrustNoticeConfig); ok {
		return strings.TrimSpace(nc.ReporterTrustAwaitingLabel())
	}
	return "needs-triage"
}

func reporterTrustCommentEnabled(ra ReporterAdmitter) bool {
	if nc, ok := ra.(ReporterTrustNoticeConfig); ok {
		return nc.ReporterTrustCommentEnabled()
	}
	return true
}

// reporterTrustClankerConfig returns the clanker-requested settings when the
// policy is on, or ok=false when it is off or the filter does not carry them.
func reporterTrustClankerConfig(ra any) (ReporterTrustClankerConfig, bool) {
	cc, ok := ra.(ReporterTrustClankerConfig)
	if !ok || !cc.ReporterTrustClankerRequestedOn() {
		return nil, false
	}
	return cc, true
}

func trimNonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// reporterTrustWaitComment renders the wait notice with github.com links; see
// reporterTrustWaitCommentAt for the host-aware form the client posts.
func reporterTrustWaitComment(repo, addedLabel string, ra ReporterAdmitter) string {
	return reporterTrustWaitCommentAt("https://github.com", repo, repo, addedLabel, ra)
}

// qualifiedRepo returns owner/repo, applying the client org to a bare name.
func (c *Client) qualifiedRepo(repo string) string {
	owner, name := c.splitRepo(repo)
	return owner + "/" + name
}

// reporterTrustWebBase is the web base the wait notice links to, derived from
// the client's API URL so a GHE hive does not send reporters to github.com.
func (c *Client) reporterTrustWebBase() string {
	if c == nil || c.client == nil || c.client.BaseURL == nil {
		return "https://github.com"
	}
	if base := webBaseFromAPIURL(c.client.BaseURL.String()); base != "" {
		return base
	}
	return "https://github.com"
}

func reporterTrustWaitCommentAt(webBase, repo, linkRepo, addedLabel string, ra ReporterAdmitter) string {
	trusted := strings.Join(reporterTrustTrustedAssociationsForNotice(ra), ", ")
	required := reporterTrustRequiredLabelsForNotice(ra)
	labelText := "the label `" + required[0] + "`"
	if len(required) > 1 {
		quoted := make([]string, 0, len(required))
		for _, label := range required {
			quoted = append(quoted, "`"+label+"`")
		}
		labelText = "one of the labels " + strings.Join(quoted, ", ")
	}
	body := reporterTrustWaitMarker(repo, addedLabel) + "\n" +
		"Thanks — this hive only works issues from " + trusted + " automatically. " +
		"A maintainer can admit this one by adding " + labelText + " (configured in `issue_filter.reporter_trust.untrusted_require_labels`). " +
		"Until then the hive will not claim, label, or open PRs for it. " +
		"See " + strings.TrimRight(webBase, "/") + "/" + linkRepo + "/blob/HEAD/GOVERNANCE.md#reporter-trust-and-escalation for what these terms mean and how to become a trusted reporter."
	if cc, ok := reporterTrustClankerConfig(ra); ok {
		body += "\n\n" + clankerRequestedPointer +
			" Once your relay is connected, this issue will be offered to it like any other queued work." +
			clankerRequestedAddendum(cc)
	}
	return body
}

func (c *Client) markReporterTrustAwaiting(ctx context.Context, repo string, issue *gh.Issue, labels []string, ra ReporterAdmitter, budget *reporterTrustWaitBudget) ([]*gh.IssueComment, bool) {
	number := issue.GetNumber()
	if !reporterTrustCommentEnabled(ra) {
		return nil, false
	}
	all, err := c.reporterTrustWaitCommentList(ctx, repo, number)
	if err != nil {
		c.warnReporterTrustWait("comment scan failed", repo, number, err)
		return nil, false
	}
	comments := reporterTrustWaitBodies(all)
	if len(comments) > 0 {
		return all, true
	}
	if !budget.reserve() {
		if c != nil && c.logger != nil {
			c.logger.Info("reporter trust wait notice budget exhausted", slog.String("repo", repo), slog.Int("number", number))
		}
		return all, true
	}

	label := reporterTrustAwaitingLabel(ra)
	addedLabel := ""
	if label != "" && !hasExactLabel(labels, label) {
		if err := c.EnsureIssueLabel(ctx, repo, label, "ededed", "Awaiting maintainer triage before the hive works it"); err != nil {
			c.warnReporterTrustWait("label ensure failed", repo, number, err)
		} else if err := c.AddLabels(ctx, repo, number, []string{label}); err != nil {
			c.warnReporterTrustWait("label add failed", repo, number, err)
		} else {
			addedLabel = label
			c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
				WriteTarget{Repo: c.reporterTrustAuditRepo(repo), Number: number}, "label", label, "reason", "reporter_trust_wait")
		}
	}
	for _, required := range reporterTrustRequiredLabelsForNotice(ra) {
		if err := c.EnsureIssueLabel(ctx, repo, required, "0e8a16", "A maintainer admitted this issue for the hive to work"); err != nil {
			c.warnReporterTrustWait("admission label ensure failed", repo, number, err)
		}
	}
	if err := c.CreateIssueComment(ctx, repo, number, reporterTrustWaitCommentAt(c.reporterTrustWebBase(), repo, c.qualifiedRepo(repo), addedLabel, ra)); err != nil {
		c.warnReporterTrustWait("comment post failed", repo, number, err)
		if addedLabel != "" {
			if removeErr := c.RemoveLabel(ctx, repo, number, addedLabel); removeErr != nil {
				c.warnReporterTrustWait("label cleanup failed", repo, number, removeErr)
			}
		}
		return all, true
	}
	c.recordWriteAudit(AuditActionReporterTrustWaitNoticed, hiveWriteMeta(),
		WriteTarget{Repo: c.reporterTrustAuditRepo(repo), Number: number}, "label", addedLabel)
	return all, true
}

func (c *Client) clearReporterTrustAwaiting(ctx context.Context, repo string, issue *gh.Issue, labels []string, ra ReporterAdmitter) []string {
	label := reporterTrustAwaitingLabel(ra)
	if label == "" || !hasExactLabel(labels, label) {
		return labels
	}
	comments, err := c.reporterTrustWaitComments(ctx, repo, issue.GetNumber())
	if err != nil {
		c.warnReporterTrustWait("comment scan failed", repo, issue.GetNumber(), err)
		return labels
	}
	if !reporterTrustWaitMarkedAdded(comments, label) {
		return labels
	}
	if err := c.RemoveLabel(ctx, repo, issue.GetNumber(), label); err != nil {
		c.warnReporterTrustWait("label remove failed", repo, issue.GetNumber(), err)
		return labels
	}
	c.recordWriteAudit(AuditActionReporterTrustWaitCleared, hiveWriteMeta(),
		WriteTarget{Repo: c.reporterTrustAuditRepo(repo), Number: issue.GetNumber()}, "label", label)
	return withoutExactLabel(labels, label)
}

func (c *Client) reporterTrustAuditRepo(repo string) string {
	owner, repoName := c.splitRepo(repo)
	return owner + "/" + repoName
}

func (c *Client) reporterTrustWaitComments(ctx context.Context, repo string, number int) ([]string, error) {
	all, err := c.reporterTrustWaitCommentList(ctx, repo, number)
	if err != nil {
		return nil, err
	}
	return reporterTrustWaitBodies(all), nil
}

// reporterTrustWaitCommentList lists every comment on the issue. The wait
// notice scan reads the marker bodies from it, and the enumeration reuses
// the same list for the issue's newest person comment
// (issue_person_comment.go), so that costs no second read.
func (c *Client) reporterTrustWaitCommentList(ctx context.Context, repo string, number int) ([]*gh.IssueComment, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	opts := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var out []*gh.IssueComment
	for {
		comments, resp, err := c.client.Issues.ListComments(ctx, owner, repoName, number, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, comments...)
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

// reporterTrustWaitBodies are the bodies of the comments that carry the
// wait notice marker.
func reporterTrustWaitBodies(comments []*gh.IssueComment) []string {
	var out []string
	for _, comment := range comments {
		body := comment.GetBody()
		if strings.Contains(body, reporterTrustWaitMarkerPrefix) {
			out = append(out, body)
		}
	}
	return out
}

func reporterTrustWaitMarkedAdded(comments []string, label string) bool {
	want := strings.TrimSpace(label)
	for _, body := range comments {
		start := strings.Index(body, reporterTrustWaitMarkerPrefix)
		if start < 0 {
			continue
		}
		rest := body[start+len(reporterTrustWaitMarkerPrefix):]
		end := strings.Index(rest, "-->")
		if end < 0 {
			continue
		}
		for _, field := range strings.Fields(rest[:end]) {
			raw, ok := strings.CutPrefix(field, "added-label=")
			if !ok {
				continue
			}
			got, err := url.QueryUnescape(raw)
			if err == nil && strings.EqualFold(strings.TrimSpace(got), want) {
				return true
			}
		}
	}
	return false
}

func (c *Client) warnReporterTrustWait(msg, repo string, number int, err error) {
	if c == nil || c.logger == nil || err == nil {
		return
	}
	c.logger.Warn("reporter trust wait "+msg, slog.String("repo", repo), slog.Int("number", number), slog.String("error", err.Error()))
}

func hasExactLabel(labels []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

func withoutExactLabel(labels []string, drop string) []string {
	out := labels[:0]
	for _, label := range labels {
		if !strings.EqualFold(strings.TrimSpace(label), strings.TrimSpace(drop)) {
			out = append(out, label)
		}
	}
	return out
}
