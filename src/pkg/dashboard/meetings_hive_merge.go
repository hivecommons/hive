package dashboard

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The merge pipeline for the meeting attendee ("Betty, what does the merge
// pipeline look like?", "what's ready to merge?"). The open PRs are read
// from the same in-memory status snapshot /api/status serves, with the
// merge verdicts the status rows carry (eligible, outstanding, blocked with
// its reason), in-process and in milliseconds. Nothing is fetched and
// nothing is written.

const (
	// hiveMergeMaxChars bounds the whole brief. The PRs named in each group
	// are capped by hiveStatusList (hiveStatusMaxListed), like the status
	// brief's lists.
	hiveMergeMaxChars = 1400
	// hiveMergeTextCap truncates one PR's title or blocking reason.
	hiveMergeTextCap = 80
)

// HiveMergeBrief is the hive's merge pipeline as plain sentences for the
// meeting attendee: the open PRs that are eligible to merge, and the ones
// waiting or blocked with what stands in the way.
func (s *Server) HiveMergeBrief(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	status := s.chatStatusSnapshot()
	if status == nil {
		return "", errHiveStatusUnavailable
	}
	now := time.Now()
	status = hiveStatusEnriched(status, s.statusWithOverviewBands(status, now.UTC()))
	snap := chatBuildSnapshot(status, "", now, nil)
	return hiveMergeBrief(snap), nil
}

// hiveMergeBrief words the pipeline: eligible PRs first, then the ones
// held back, each with the reason the hive holds (CI, review, conflicts,
// the verdict's own words). A PR the sweep has not verdicted yet is
// counted apart rather than guessed at.
func hiveMergeBrief(snap chatSnapshot) string {
	t := snap.Totals
	if t == nil {
		t = &chatSnapshotTotals{}
	}
	var eligible, held, unverdicted []string
	for _, pr := range snap.PRs {
		line := pr.Ref + " " + chatTruncate(pr.Title, hiveMergeTextCap)
		state, reason := hiveMergeVerdict(pr.MergeVerdict)
		switch state {
		case string(github.MergeVerdictEligible):
			eligible = append(eligible, line)
			continue
		case "":
			unverdicted = append(unverdicted, line)
			continue
		}
		why := hiveMergeWhyHeld(pr, reason)
		if why == "" {
			unverdicted = append(unverdicted, line)
			continue
		}
		held = append(held, line+" ("+chatTruncate(why, hiveMergeTextCap)+")")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Merge pipeline: %d open PRs", t.OpenPRs)
	if t.OpenPRs != len(snap.PRs) && len(snap.PRs) > 0 {
		fmt.Fprintf(&b, " (%d listed)", len(snap.PRs))
	}
	b.WriteString(".")
	hiveStatusList(&b, " Eligible to merge", eligible)
	hiveStatusList(&b, " Held back", held)
	if len(unverdicted) > 0 {
		hiveStatusList(&b, " No merge verdict recorded yet", unverdicted)
	}
	if len(eligible) == 0 && len(held) == 0 && len(unverdicted) == 0 {
		b.WriteString(" The pipeline is empty: no open PR is listed right now.")
	}
	return chatTruncate(b.String(), hiveMergeMaxChars)
}

// hiveMergeVerdict splits a snapshot merge verdict into its state and its
// reason ("blocked: CI is failing" -> "blocked", "CI is failing").
func hiveMergeVerdict(verdict string) (state, reason string) {
	verdict = strings.TrimSpace(verdict)
	if verdict == "" {
		return "", ""
	}
	if i := strings.Index(verdict, ":"); i >= 0 {
		return strings.TrimSpace(verdict[:i]), strings.TrimSpace(verdict[i+1:])
	}
	return verdict, ""
}

// hiveMergeWhyHeld words what stands between a PR and a merge, from the
// fields the hive holds: the verdict's reason first, then CI, review,
// draft and mergeable state. Empty means nothing the hive holds says.
func hiveMergeWhyHeld(pr chatSnapshotPR, verdictReason string) string {
	var why []string
	if verdictReason != "" {
		why = append(why, verdictReason)
	}
	if pr.Draft {
		why = append(why, "still a draft")
	}
	switch pr.CI {
	case "failure":
		if len(pr.Failing) > 0 {
			why = append(why, "CI failing: "+strings.Join(pr.Failing, ", "))
		} else {
			why = append(why, "CI failing")
		}
	case "running":
		why = append(why, "CI still running")
	case "":
		why = append(why, "no CI result recorded")
	}
	if pr.ReviewState == "changes_requested" {
		why = append(why, "a reviewer requested changes")
	}
	if len(pr.Reviewers) > 0 {
		why = append(why, "waiting on a review from "+strings.Join(pr.Reviewers, ", "))
	}
	switch pr.Mergeable {
	case "dirty":
		why = append(why, "merge conflicts")
	case "behind":
		why = append(why, "behind the base branch")
	case "blocked":
		why = append(why, "GitHub reports the merge blocked")
	}
	return strings.Join(why, "; ")
}
