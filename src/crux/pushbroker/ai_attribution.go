package pushbroker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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

// cleanOutgoingAttribution keeps AI tool attribution off every outgoing
// commit the lane authored (hivecommons/hive#20620): a Co-authored-by naming
// Claude, Copilot or another AI tool, a Signed-off-by naming one, or a
// "Generated with" footer. HEAD has
// already had the lines removed by sanitizeHeadCommitMessage; an older
// outgoing commit that still carries one is rewritten by replaying the
// outgoing commits onto the base with the lines removed
// (replayWithoutAttribution). Every replayed commit keeps its tree, author,
// committer, dates and every other message line, its own Signed-off-by included,
// and the new HEAD still descends from the base, so the push stays a fast
// forward. Only when the replay is not possible (a merge in the range, a
// range that does not sit on the base, a person's commit that would have to
// move) is the push refused, naming the line to remove. A person's commit is
// the person's to word and never by itself triggers anything. It reports
// whether HEAD was rewritten. The switch is prosefilter.AIAttributionEnv.
func (b *Broker) cleanOutgoingAttribution(ctx context.Context, base string, baseExists bool) (bool, error) {
	if !prosefilter.AIAttributionEnabled() {
		return false, nil
	}
	lane, ok, err := b.signoffLane(ctx)
	if err != nil || !ok {
		return false, err
	}
	// The same outgoing-commit read the sign-off guard makes (merges
	// skipped: a merge-from-base message is git's, not the agent's).
	out, err := b.git(ctx, outgoingCommitLogArgs(base, baseExists)...)
	if err != nil {
		return false, fmt.Errorf("reading outgoing commits for the AI attribution guard: %w", err)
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
		lines := prosefilter.LaneAttributionLines(parts[5])
		if len(lines) == 0 {
			continue
		}
		replayErr := b.replayWithoutAttribution(ctx, base, baseExists, lane)
		if replayErr == nil {
			if b.Logger != nil {
				b.Logger.Info("pushbroker removed AI tool attribution from older outgoing commits", "repo", b.Repo, "branch", b.Branch)
			}
			return true, nil
		}
		return false, fmt.Errorf("pushbroker: refusing to push commit %s by %s <%s>: it carries AI tool attribution (%q), and hive commits never credit an AI tool, and the broker could not rewrite it (%v). Remove that line from the commit message (git rebase for an earlier commit), keep the lane's own Signed-off-by, and push again", shortSHA(strings.TrimSpace(parts[0])), authorName, authorEmail, lines[0], replayErr)
	}
	return false, nil
}

// commitIdentRE parses a commit object's author or committer header value:
// "Name <email> <unix seconds> <tz offset>".
var commitIdentRE = regexp.MustCompile(`^(.*?) <([^<>]*)> (\d+ [+-]\d{4})$`)

// replayWithoutAttribution rewrites the outgoing commits (base..HEAD, a
// linear run of single-parent commits sitting directly on base) so none of
// the lane's carries AI tool attribution, then points the branch at the new
// tip. A commit whose message and parent are unchanged keeps its id, so the
// untouched prefix of the run is not rewritten at all.
func (b *Broker) replayWithoutAttribution(ctx context.Context, base string, baseExists bool, lane gitidentity.SignoffLane) error {
	if !baseExists {
		return errors.New("no base to replay onto")
	}
	baseOut, err := b.git(ctx, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return err
	}
	oldHead, err := b.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	listing, err := b.git(ctx, "rev-list", "--reverse", "--parents", base+"..HEAD")
	if err != nil {
		return err
	}
	prev := strings.TrimSpace(string(baseOut))
	for _, line := range strings.Split(strings.TrimSpace(string(listing)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return fmt.Errorf("commit %s is a merge or a root commit", shortSHA(fields[0]))
		}
		sha, parent := fields[0], fields[1]
		raw, err := b.git(ctx, "cat-file", "commit", sha)
		if err != nil {
			return err
		}
		header, msg, _ := strings.Cut(string(raw), "\n\n")
		var tree string
		var author, committer []string
		for _, h := range strings.Split(header, "\n") {
			key, val, _ := strings.Cut(h, " ")
			switch key {
			case "tree":
				tree = val
			case "author":
				author = commitIdentRE.FindStringSubmatch(val)
			case "committer":
				committer = commitIdentRE.FindStringSubmatch(val)
			}
		}
		if tree == "" || author == nil || committer == nil {
			return fmt.Errorf("commit %s has an unreadable header", shortSHA(sha))
		}
		clean := msg
		if lane.Matches(author[1], author[2]) {
			clean, _ = prosefilter.StripLaneAttribution(msg)
		}
		if clean == msg && parent == prev {
			prev = sha
			continue
		}
		if !lane.Matches(author[1], author[2]) {
			return fmt.Errorf("commit %s by %s <%s> would have to move", shortSHA(sha), author[1], author[2])
		}
		env := append(b.gitEnv(),
			"GIT_AUTHOR_NAME="+author[1], "GIT_AUTHOR_EMAIL="+author[2], "GIT_AUTHOR_DATE=@"+author[3],
			"GIT_COMMITTER_NAME="+committer[1], "GIT_COMMITTER_EMAIL="+committer[2], "GIT_COMMITTER_DATE=@"+committer[3])
		newSHA, err := b.runner().Run(ctx, b.Workspace, env, "git", "commit-tree", tree, "-p", prev, "-m", strings.TrimRight(clean, "\n"))
		if err != nil {
			return fmt.Errorf("git commit-tree: %w", err)
		}
		prev = strings.TrimSpace(string(newSHA))
	}
	if prev == strings.TrimSpace(string(oldHead)) {
		return errors.New("nothing to rewrite")
	}
	_, err = b.git(ctx, "update-ref", "-m", "pushbroker: remove AI tool attribution", "HEAD", prev, strings.TrimSpace(string(oldHead)))
	return err
}

// rejudgeReplayedHead re-reads HEAD after replayWithoutAttribution rewrote
// the outgoing commits and runs the sign-off and changed-files guards again
// on what now leaves.
func (b *Broker) rejudgeReplayedHead(ctx context.Context, res *Result, base string, baseExists bool) error {
	commit, err := b.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("reading HEAD after removing AI attribution: %w", err)
	}
	res.Commit = strings.TrimSpace(string(commit))
	if err := b.rejectForgedLaneSignoffs(ctx, base, baseExists); err != nil {
		return err
	}
	return b.guardChangedFiles(ctx, res)
}
