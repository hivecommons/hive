package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/worksource"
)

// kickNoProgressParkTimeout bounds the label + comment pair the no-progress
// ledger posts when it parks an item (hivecommons/hive#22337).
const kickNoProgressParkTimeout = 30 * time.Second

// kickNoProgressParker turns a governor no-progress escalation into the
// operator-visible park: needs-human on each item the stuck kick named, with
// ONE comment per item that names the repeated key and outcome. The governor's
// ledger fires the observer once per run, so this is one comment, not one per
// cycle.
//
// The write is not a platform sweep over repos nobody asked the hive to touch:
// the agent was kicked on these items, which is exactly the case the
// write-back gate exempts (pkg/writeback/kinds.go, "agent kicks on items already
// labelled for the hive"). The calls still carry the usual annotation so the
// direct-write ratchet sees them as deliberate.
func kickNoProgressParker(ctx context.Context, client func() *github.Client, logger *slog.Logger) governor.NoProgressObserver {
	return func(esc governor.NoProgressEscalation) {
		if client == nil {
			return
		}
		gh := client()
		if gh == nil {
			if logger != nil {
				logger.Warn("no-progress ledger: no GitHub client; cannot park the item",
					"agent", esc.Agent, "outcome", esc.Outcome, "refs", esc.Refs)
			}
			return
		}
		if len(esc.Refs) == 0 {
			if logger != nil {
				logger.Warn("no-progress ledger: escalated with no item ref to park",
					"agent", esc.Agent, "repo", esc.Repo, "outcome", esc.Outcome)
			}
			return
		}
		body := kickNoProgressComment(esc)
		go func() {
			pctx, cancel := context.WithTimeout(ctx, kickNoProgressParkTimeout)
			defer cancel()
			seen := make(map[string]struct{}, len(esc.Refs))
			for _, raw := range esc.Refs {
				ref, ok := worksource.ParseKey(raw)
				if !ok || ref.Repo == "" || ref.Number <= 0 {
					continue
				}
				key := fmt.Sprintf("%s#%d", ref.Repo, ref.Number)
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				// Kicks that moved nothing: the hive's steps are spent, which
				// is the stuck state, not a question (hivecommons/hive#27691).
				itemCtx, _, admitted := gh.ParkForPerson(pctx, ref.Repo, ref.Number, github.ParkIntent{
					Producer: "kick-no-progress",
					Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, WorkerFailed: true},
					Tried:    askpolicy.StepsSpent(),
				})
				if !admitted {
					continue
				}
				if err := gh.AddLabels(itemCtx, ref.Repo, ref.Number, []string{escalation.NeedsHumanLabel}); err != nil { // writeback:gated
					if logger != nil {
						logger.Warn("no-progress ledger: needs-human label failed", "item", key, "error", err)
					}
				}
				if err := gh.CreateIssueComment(itemCtx, ref.Repo, ref.Number, body); err != nil { // writeback:gated
					if logger != nil {
						logger.Warn("no-progress ledger: park comment failed", "item", key, "error", err)
					}
				}
			}
		}()
	}
}

// kickNoProgressComment is the single operator-facing note. It names the
// repeated key (prompt hash and head) and the outcome, because the next person
// needs to know what to change to make the lane move again.
func kickNoProgressComment(esc governor.NoProgressEscalation) string {
	head := esc.HeadSHA
	if head == "" {
		head = "unknown"
	}
	var b strings.Builder
	b.WriteString("hive: parked — the same kick produced no visible progress repeatedly.\n\n")
	fmt.Fprintf(&b, "Agent `%s` was kicked on this item %d times with the same prompt and head, and each turn ended `%s`.\n\n",
		esc.Agent, esc.Count, esc.Outcome)
	fmt.Fprintf(&b, "- Prompt hash: `%s`\n- Head: `%s`\n- Last seen: %s\n\n",
		esc.PromptHash, head, esc.At.UTC().Format(time.RFC3339))
	b.WriteString("The `needs-human` label keeps this item out of the agent's work list. Remove it after changing the item's state or head (or the agent's kick prompt); the next kick that differs resumes the lane.\n")
	return b.String()
}
