package prnotice

import (
	"fmt"
	"strings"
)

// Rendering (hivecommons/hive#25213).
//
// One notice is one send per channel, naming every operator it is for, so
// an occurrence that reaches three operators on Slack is one Slack message
// with "for: @a, @b, @c" rather than three. Every notice carries what the
// spec lists for its event: repo, number, title, link, author and author
// kind; a stage notice adds the previous and new stage; a merge notice
// names the merger and the path; a close notice names who closed it.

const (
	// PriorityLow, PriorityDefault and PriorityHigh are the ntfy-style
	// integer priorities a Sender receives. Merge and close are high —
	// they are terminal and immediate; stage and health notices are
	// default.
	PriorityLow     = 2
	PriorityDefault = 3
	PriorityHigh    = 4

	// maxSummaryLines bounds one summary body so a long burst stays a
	// message a channel will accept; the rest are counted, not lost from
	// the audit.
	maxSummaryLines = 50
)

// RenderTitle is a notice's channel title.
func RenderTitle(n Notice) string {
	repo := shortRepo(n.Repo)
	switch n.Event {
	case EventMerged:
		return fmt.Sprintf("[%s] PR #%d merged", repo, n.Number)
	case EventClosed:
		return fmt.Sprintf("[%s] PR #%d closed without merging", repo, n.Number)
	case EventStalled:
		return fmt.Sprintf("[%s] PR #%d stalled", repo, n.Number)
	default:
		return fmt.Sprintf("[%s] PR #%d moved to %s", repo, n.Number, orUnknown(n.ToStage))
	}
}

// RenderBody is a notice's channel body for the operators it is for.
func RenderBody(n Notice, users []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "repo: %s\n", n.Repo)
	prLine := fmt.Sprintf("pr: #%d", n.Number)
	if n.Title != "" {
		prLine += " " + n.Title
	}
	fmt.Fprintf(&b, "%s\n", prLine)
	fmt.Fprintf(&b, "url: %s\n", orUnknown(n.URL))
	fmt.Fprintf(&b, "author: %s (%s)\n", orUnknown(n.Author), authorLabel(n.AuthorKind))
	switch n.Event {
	case EventMerged:
		fmt.Fprintf(&b, "merged by: %s\n", orUnknown(n.MergedBy))
		fmt.Fprintf(&b, "merge path: %s\n", orUnknown(n.MergePath))
	case EventClosed:
		fmt.Fprintf(&b, "closed by: %s\n", orUnknown(n.ClosedBy))
	case EventStalled:
		fmt.Fprintf(&b, "stage: %s (stalled)\n", orUnknown(n.ToStage))
	default:
		fmt.Fprintf(&b, "stage: %s -> %s\n", orUnknown(n.FromStage), orUnknown(n.ToStage))
	}
	fmt.Fprintf(&b, "for: %s\n", mentionList(users))
	return strings.TrimRight(b.String(), "\n")
}

// SummaryTitle is a burst summary's channel title.
func SummaryTitle(items []BurstItem) string {
	return fmt.Sprintf("PR notices: %d in this window", len(items))
}

// SummaryBody lists a burst summary's items and every operator it is for.
// Items carry their own rendered line so the summary reflects the state at
// the moment each notice became due.
func SummaryBody(items []BurstItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d PR notices were due within the burst window:\n", len(items))
	for i, it := range items {
		if i == maxSummaryLines {
			fmt.Fprintf(&b, "- and %d more\n", len(items)-maxSummaryLines)
			break
		}
		fmt.Fprintf(&b, "- %s\n", it.Line)
	}
	fmt.Fprintf(&b, "for: %s", mentionList(summaryUsers(items)))
	return b.String()
}

// RenderLine is the one-line form of a notice used inside a summary.
func RenderLine(n Notice) string {
	title := RenderTitle(n)
	if n.URL != "" {
		return title + " " + n.URL
	}
	return title
}

func summaryUsers(items []BurstItem) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range items {
		for _, u := range it.Users {
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

func mentionList(users []string) string {
	if len(users) == 0 {
		return "(nobody)"
	}
	out := make([]string, 0, len(users))
	for _, u := range users {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if strings.HasPrefix(u, "@") {
			out = append(out, u)
			continue
		}
		out = append(out, "@"+u)
	}
	if len(out) == 0 {
		return "(nobody)"
	}
	return strings.Join(out, ", ")
}

// shortRepo is the display form of a repo: the name after the owner.
func shortRepo(repo string) string {
	if i := strings.LastIndex(repo, "/"); i >= 0 && i+1 < len(repo) {
		return repo[i+1:]
	}
	return repo
}

// authorLabel is the human word for an author kind.
func authorLabel(kind string) string {
	switch authorKind(kind) {
	case "person":
		return "person"
	case "clanker":
		return "contributor clanker"
	case "hive":
		return "hive"
	case "bot":
		return "bot"
	case "":
		return "unknown"
	default:
		return authorKind(kind)
	}
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}
