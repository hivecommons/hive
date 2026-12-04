package dashboard

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Repositories for the meeting attendee ("Betty, what repos does this hive
// manage?"). The managed repos are read from the same in-memory status
// snapshot /api/status serves and the Overview counts (status.Repos, with
// each repo's open items from the canonical open-items set), in-process and
// in milliseconds. Reference repos (project.reference_repos) are studied,
// not managed, and are not listed. Nothing is fetched and nothing is
// written.

const (
	// hiveReposMaxListed bounds the repos named in one answer; a hive
	// managing many repos still says the total.
	hiveReposMaxListed = 8
	// hiveReposMaxChars bounds the whole brief.
	hiveReposMaxChars = 1200
	// hiveReposTextCap truncates one repo's notes (stale wording).
	hiveReposTextCap = 80
)

// HiveReposBrief is the repositories this hive manages, each with its open
// issues and PRs, as plain sentences for the meeting attendee.
func (s *Server) HiveReposBrief(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	status := s.chatStatusSnapshot()
	if status == nil {
		return "", errHiveStatusUnavailable
	}
	now := time.Now()
	status = hiveStatusEnriched(status, s.statusWithOverviewBands(status, now.UTC()))
	return hiveReposBrief(status), nil
}

// hiveReposBrief words the managed repos, largest open backlog first, with
// each repo's open issues and PRs from the canonical open-items set. A repo
// whose issue list is still pending says so instead of printing a zero, and
// a stale count is never worded as fresh.
func hiveReposBrief(status *StatusPayload) string {
	counts := map[string]FrontendRepoOpenItems{}
	for _, r := range status.OpenItems.Repos {
		counts[r.Repo] = r
	}
	type row struct {
		name  string
		open  int
		words string
	}
	var rows []row
	for _, repo := range status.Repos {
		name := overviewRepoName(repo)
		c, ok := counts[name]
		if !ok {
			// The canonical set has not been derived for this snapshot; the
			// repo's own counts stand in rather than a silent zero.
			c = FrontendRepoOpenItems{Repo: name, Issues: repo.Issues, PRs: repo.PRs}
		}
		words := fmt.Sprintf("%d open issues, %d open PRs", c.Issues, c.PRs)
		switch {
		case c.IssuesSyncing:
			words = fmt.Sprintf("issues still syncing, %d open PRs", c.PRs)
		case c.Stale:
			words += ", last-good figures"
		}
		if u := c.Unlisted; u.Issues > 0 || u.PRs > 0 {
			words += fmt.Sprintf(" (plus %d unlisted issues, %d unlisted PRs, not in these counts)", u.Issues, u.PRs)
		}
		rows = append(rows, row{name: name, open: c.Issues + c.PRs, words: chatTruncate(words, hiveReposTextCap)})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].open != rows[j].open {
			return rows[i].open > rows[j].open
		}
		return rows[i].name < rows[j].name
	})
	var b strings.Builder
	managed := "repositories"
	if len(rows) == 1 {
		managed = "repository"
	}
	fmt.Fprintf(&b, "This hive manages %d %s", len(rows), managed)
	if n := len(status.ReferenceRepos); n > 0 {
		repos := "repositories"
		if n == 1 {
			repos = "repository"
		}
		fmt.Fprintf(&b, " (and studies %d reference %s it does not work)", n, repos)
	}
	b.WriteString(".")
	if len(rows) == 0 {
		b.WriteString(" No repository is configured on this hive.")
		return chatTruncate(b.String(), hiveReposMaxChars)
	}
	b.WriteString(" Largest open backlogs first:")
	for i, r := range rows {
		if i == hiveReposMaxListed {
			fmt.Fprintf(&b, "; and %d more", len(rows)-i)
			break
		}
		if i > 0 {
			b.WriteString(";")
		}
		b.WriteString(" " + r.name + " (" + r.words + ")")
	}
	b.WriteString(".")
	return chatTruncate(b.String(), hiveReposMaxChars)
}
