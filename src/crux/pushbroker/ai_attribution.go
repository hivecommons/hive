package pushbroker

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/prosefilter"
)

// outgoingCommitLogArgs is the git log of the outgoing non-merge commits
// (base..HEAD, or HEAD alone for a new branch), one record per commit:
// sha, author name, author email, committer name, committer email and the
// raw message, NUL-separated and ended by 0x1e.
func outgoingCommitLogArgs(base string, baseExists bool) []string {
	const format = "--format=%H%x00%an%x00%ae%x00%cn%x00%ce%x00%B%x1e"
	if baseExists {
		return []string{"log", "--no-merges", format, base + "..HEAD"}
	}
	return []string{"log", "-1", "--no-merges", format, "HEAD"}
}

// signoffLane resolves the identities the pushing lane commits as: its git
// identity, plus the App bot noreply address on App-authored hives. ok is
// false when the lane has no derivable identity; Emails[0] is the git one.
func (b *Broker) signoffLane(ctx context.Context) (lane gitidentity.SignoffLane, ok bool, err error) {
	laneName, laneEmail, err := b.laneGitIdentity(ctx)
	if err != nil {
		return gitidentity.SignoffLane{}, false, err
	}
	if laneName == "" || laneEmail == "" {
		return gitidentity.SignoffLane{}, false, nil
	}
	lane = gitidentity.SignoffLane{Name: laneName, Emails: []string{laneEmail}}
	if b.AgentName != "" {
		if _, appEmail, ok := gitidentity.AppLinkedAgentIdentity(strings.TrimSpace(b.AgentName), b.AppBotUserID, b.AppBotLogin); ok && !strings.EqualFold(appEmail, laneEmail) {
			lane.Emails = append(lane.Emails, appEmail)
		}
	}
	return lane, true, nil
}

// rejectAIAttribution refuses the push when an outgoing commit the lane
// authored still carries AI tool attribution after the HEAD amend: a
// Co-authored-by naming Claude, Copilot or another AI tool, or a "Generated
// with" footer (hivecommons/hive#20620). HEAD has had the lines removed by
// sanitizeHeadCommitMessage, so this catches an older outgoing commit (which
// the broker never rebases) or a HEAD whose amend failed. A person's commit
// the lane carries is the person's to word and is left alone. The switch is
// prosefilter.AIAttributionEnv.
func (b *Broker) rejectAIAttribution(ctx context.Context, base string, baseExists bool) error {
	if !prosefilter.AIAttributionEnabled() {
		return nil
	}
	lane, ok, err := b.signoffLane(ctx)
	if err != nil || !ok {
		return err
	}
	// The same outgoing-commit read the sign-off guard makes (merges
	// skipped: a merge-from-base message is git's, not the agent's).
	out, err := b.git(ctx, outgoingCommitLogArgs(base, baseExists)...)
	if err != nil {
		return fmt.Errorf("reading outgoing commits for the AI attribution guard: %w", err)
	}
	for _, record := range strings.Split(string(out), "\x1e") {
		parts := strings.SplitN(strings.Trim(record, "\n"), "\x00", 6)
		if len(parts) < 6 {
			continue
		}
		authorName, authorEmail := strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		if !lane.Matches(authorName, authorEmail) {
			continue
		}
		if lines := prosefilter.AIAttributionLines(parts[5]); len(lines) > 0 {
			return fmt.Errorf("pushbroker: refusing to push commit %s by %s <%s>: it carries AI tool attribution (%q), and hive commits never credit an AI tool. Remove that line from the commit message (git rebase for an earlier commit), keep the Signed-off-by, and push again", shortSHA(strings.TrimSpace(parts[0])), authorName, authorEmail, lines[0])
		}
	}
	return nil
}
