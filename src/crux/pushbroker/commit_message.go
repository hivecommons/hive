package pushbroker

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux/prosefilter"
)

// sanitizeHeadCommitMessage applies the shared prose filter
// (hivecommons/hive#19103) to the outgoing HEAD commit's message and amends
// it when a dash was rewritten. It reports whether it amended HEAD.
//
// A commit message travels inside the pushed git objects, so the egress proxy
// cannot rewrite it in transit without changing object ids. The broker is
// the one place hive touches an agent's commits before they leave, and it
// already amends HEAD for the trailing-newline rule, so it is where the
// message is fixed. Only HEAD is rewritten: an older outgoing commit would
// need a rebase of the agent's branch, which the broker never does. Hive
// squash-merges, and the squash commit message hive authors is filtered, so
// what lands on the default branch is clean either way.
//
// The amend keeps the tree, the author and every trailer (Signed-off-by
// included); --cleanup=verbatim keeps the message byte-for-byte apart from
// the rewritten dashes. The switch is prosefilter.AgentWritesEnv.
//
// The same amend removes AI tool attribution from the message
// (hivecommons/hive#20620): a Co-authored-by naming Claude, Copilot or another
// AI tool, a "Generated with" footer, and a Signed-off-by naming an AI tool
// (hivecommons/hive#26730). A human co-author and every other Signed-off-by
// stay, and only a HEAD the lane authored is touched (a
// person's commit is theirs to word). Its switch is
// prosefilter.AIAttributionEnv. An older outgoing commit that still carries
// such a line is handled afterwards by cleanOutgoingAttribution.
//
// It is best-effort: a rewrite never blocks a push by itself. A failure to
// read or amend the message is logged and the commit leaves as the agent
// wrote it (cleanOutgoingAttribution then deals with one that still credits
// an AI).
func (b *Broker) sanitizeHeadCommitMessage(ctx context.Context) bool {
	amended, err := b.rewriteHeadCommitMessage(ctx)
	if err != nil && b.Logger != nil {
		b.Logger.Warn("pushbroker could not rewrite dashes or AI attribution in the HEAD commit message; pushing it unchanged",
			"repo", b.Repo, "branch", b.Branch, "error", err)
	}
	return amended && err == nil
}

func (b *Broker) rewriteHeadCommitMessage(ctx context.Context) (amended bool, err error) {
	dashes, attribution := prosefilter.AgentWritesEnabled(), prosefilter.AIAttributionEnabled()
	if !dashes && !attribution {
		return false, nil
	}
	// cat-file gives the message exactly as stored; `git log --format=%B`
	// appends a newline, which --cleanup=verbatim would then keep.
	raw, err := b.git(ctx, "cat-file", "commit", "HEAD")
	if err != nil {
		return false, fmt.Errorf("reading HEAD commit message: %w", err)
	}
	// A commit object always has a blank line before its message; without
	// one msg is empty and nothing below changes it, so no separate check.
	_, msg, _ := strings.Cut(string(raw), "\n\n")
	clean := msg
	if dashes && prosefilter.HasDash(clean) {
		clean = sanitizeCommitMessage(clean)
	}
	removed := 0
	if attribution && b.headIsLanes(ctx, string(raw)) {
		clean, removed = prosefilter.StripLaneAttribution(clean)
	}
	if clean == msg {
		return false, nil
	}
	// The message goes in as one -m argument rather than through a temp file
	// (git completes a missing final newline and, with --cleanup=verbatim,
	// keeps everything else as given), so no staging file can fail. --only
	// with no paths amends the message alone; the agent's staged changes
	// stay staged and out of the commit.
	if _, err := b.git(ctx, "commit", "--amend", "--only", "--cleanup=verbatim", "-m", clean); err != nil {
		return false, err
	}
	if b.Logger != nil {
		if d := prosefilter.DashCount(msg) - prosefilter.DashCount(clean); d > 0 {
			b.Logger.Info("pushbroker rewrote dashes in the HEAD commit message", "repo", b.Repo, "branch", b.Branch,
				"dashes", d)
		}
		if removed > 0 {
			b.Logger.Info("pushbroker removed AI tool attribution from the HEAD commit message", "repo", b.Repo, "branch", b.Branch,
				"lines", removed)
		}
	}
	return true, nil
}

// sanitizeCommitMessage filters a commit message: the subject line as a
// title, the rest as prose.
func sanitizeCommitMessage(msg string) string {
	subject, rest, hasRest := strings.Cut(msg, "\n")
	subject = prosefilter.SanitizeTitle(subject)
	if !hasRest {
		return subject
	}
	return subject + "\n" + prosefilter.Sanitize(rest)
}

// headIsLanes reports whether the commit object raw was authored by the
// pushing lane. An unresolvable lane or author reads as not the lane's.
func (b *Broker) headIsLanes(ctx context.Context, raw string) bool {
	lane, ok, err := b.signoffLane(ctx)
	if err != nil || !ok {
		return false
	}
	header, _, _ := strings.Cut(raw, "\n\n")
	for _, h := range strings.Split(header, "\n") {
		if val, found := strings.CutPrefix(h, "author "); found {
			m := commitIdentRE.FindStringSubmatch(val)
			return m != nil && lane.Matches(m[1], m[2])
		}
	}
	return false
}
