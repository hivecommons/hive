package dashboard

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The open-issues list for the meeting attendee ("Betty, what issues are
// open?"). The actionable issues are read from the same in-memory status
// snapshot /api/status serves (each repo's actionable list, the queue the
// hive works), in-process and in milliseconds: highest priority first, then
// newest. Nothing is fetched and nothing is written.

const (
	// hiveIssuesMaxListed bounds the issues named in one answer.
	hiveIssuesMaxListed = 6
	// hiveIssuesMaxChars bounds the whole brief.
	hiveIssuesMaxChars = 1400
	// hiveIssuesTextCap truncates one issue's title.
	hiveIssuesTextCap = 80
)

// HiveIssuesBrief is the hive's actionable open issues as plain sentences
// for the meeting attendee: the ones the hive can work now, highest
// priority first, then newest.
func (s *Server) HiveIssuesBrief(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	status := s.chatStatusSnapshot()
	if status == nil {
		return "", errHiveStatusUnavailable
	}
	now := time.Now()
	status = hiveStatusEnriched(status, s.statusWithOverviewBands(status, now.UTC()))
	return hiveIssuesBrief(status, now), nil
}

// hiveIssuesBrief words the actionable issues: the count the Overview
// shows, then the issues named (highest priority first, then newest), each
// with its priority and age when the hive holds them.
func hiveIssuesBrief(status *StatusPayload, now time.Time) string {
	type row struct {
		ref   string
		title string
		rank  int
		fresh time.Time
	}
	var rows []row
	for _, repo := range status.Repos {
		for _, entry := range repo.ActionableIssues {
			is, ok := chatIssueFromEntry(entry)
			if !ok {
				continue
			}
			ref := chatRef(is.Repo, repo, is.Number)
			words := chatTruncate(is.Title, hiveIssuesTextCap)
			var parts []string
			if p := strings.TrimSpace(is.Priority); p != "" {
				parts = append(parts, "priority "+strings.ToLower(p))
			}
			if !is.CreatedAt.IsZero() && now.After(is.CreatedAt) {
				parts = append(parts, "opened "+hiveStatusAge(now.Sub(is.CreatedAt))+" ago")
			}
			if len(is.Assignees) > 0 {
				parts = append(parts, "assigned to "+strings.Join(is.Assignees, ", "))
			}
			if len(parts) > 0 {
				words += " (" + strings.Join(parts, ", ") + ")"
			}
			rows = append(rows, row{ref: ref, title: words, rank: hiveIssuePriorityRank(is.Priority), fresh: is.CreatedAt})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].rank != rows[j].rank {
			return rows[i].rank < rows[j].rank
		}
		return rows[i].fresh.After(rows[j].fresh)
	})
	var b strings.Builder
	fmt.Fprintf(&b, "Actionable open issues (the queue the hive works): %d", status.ActionableNow.Issues)
	if status.ActionableNow.Issues != len(rows) && len(rows) > 0 {
		fmt.Fprintf(&b, " (%d listed)", len(rows))
	}
	b.WriteString(".")
	if len(rows) == 0 {
		b.WriteString(" None right now: no actionable issue is listed.")
		return chatTruncate(b.String(), hiveIssuesMaxChars)
	}
	b.WriteString(" Highest priority first, then newest:")
	for i, r := range rows {
		if i == hiveIssuesMaxListed {
			fmt.Fprintf(&b, "; and %d more", len(rows)-i)
			break
		}
		if i > 0 {
			b.WriteString(";")
		}
		b.WriteString(" " + r.ref + " " + r.title)
	}
	b.WriteString(".")
	return chatTruncate(b.String(), hiveIssuesMaxChars)
}

// hiveIssuePriorityRank orders the priorities the hive holds: high first,
// then medium, low, anything else last (alphabetical within a rank is kept
// by the stable sort).
func hiveIssuePriorityRank(priority string) int {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "high", "p0", "p1":
		return 0
	case "medium", "p2":
		return 1
	case "low", "p3":
		return 2
	}
	return 3
}
