package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The Forgejo kick text (scheduler.ForgejoWorkSourceRule) and the forge
// relays' dispatch switches are two hand-kept copies of one contract: what a
// forge-only hive serves. This test ties them (hivecommons/hive#20321), so a
// relay change fails CI until the kick says the same thing.

// forgeRelayResult is the part of every forge relay response this test reads.
type forgeRelayResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// forgeRelayOutcome is what one request left behind: its result and whether
// it was settled .rejected.
type forgeRelayOutcome struct {
	forgeRelayResult
	rejected bool
}

// driveForgeRelay writes req into the queue dir picks, runs one scan and
// reads the result.
func driveForgeRelay(t *testing.T, h *relayHarness, dir string, req any) forgeRelayOutcome {
	t.Helper()
	path := writeRelayRequest(t, dir, "worker-1.json", req)
	h.relay.scanOnce(context.Background())
	var out forgeRelayOutcome
	readRelayResult(t, path, &out.forgeRelayResult)
	_, err := os.Stat(path + ".rejected")
	out.rejected = err == nil
	return out
}

type forgeKickParityRow struct {
	kind   string
	served bool
	// kick is, for a served kind, the tool text the kick must name; for a
	// rejected kind, the text a "not served" clause of the kick must carry.
	kick string
	// kickOmits, when set, says why the kick does not name this served
	// kind's tool yet; the kick must still never call it not served.
	kickOmits string
	// unsupported is the reason a rejected kind is answered with.
	unsupported string
	drive       func(t *testing.T) forgeRelayOutcome
}

func forgeIssueKindRow(kind, tool string, req github.IssueRequest) forgeKickParityRow {
	return forgeKickParityRow{kind: kind, served: true, kick: tool, drive: func(t *testing.T) forgeRelayOutcome {
		h := newRelayHarness(t)
		return driveForgeRelay(t, h, h.relay.issueDir, req)
	}}
}

func forgeReviewPostingRow(event string) forgeKickParityRow {
	return forgeKickParityRow{kind: "review " + event, served: true, kick: "`hive-review",
		drive: func(t *testing.T) forgeRelayOutcome {
			h := newReviewPostingHarness(t)
			h.openedPR(t)
			req := github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: event, Body: "b", Agent: "reviewer"}
			return driveForgeRelay(t, h.relayHarness, h.relay.reviewDir, req)
		}}
}

func forgeReviewEventRow(event string) forgeKickParityRow {
	return forgeKickParityRow{kind: "review " + event, kick: "`--resolve-thread`", unsupported: forgeRelayThreadUnsupported,
		drive: func(t *testing.T) forgeRelayOutcome {
			h := newPushHarness(t)
			req := github.ReviewRequest{Repo: "widgets", Number: 7, Event: event, Body: "b", Agent: "worker"}
			if event == "resolve_thread" {
				req.ThreadID = "PRRT_1"
			}
			return driveForgeRelay(t, h.relayHarness, h.relay.reviewDir, req)
		}}
}

func forgeReadKindRow(kind, tool string, number int) forgeKickParityRow {
	return forgeKickParityRow{kind: "read " + kind, served: true, kick: tool, drive: func(t *testing.T) forgeRelayOutcome {
		h := newReadHarness(t)
		return driveForgeRelay(t, h.relayHarness, h.relay.readDir, forgeReadRequest{Agent: "worker", Repo: "widgets", Kind: kind, Number: number})
	}}
}

func forgeKickParityRows() []forgeKickParityRow {
	return []forgeKickParityRow{
		forgeIssueKindRow("issue", "`hive-open-issue ", github.IssueRequest{Repo: "widgets", Title: "Broken widget rendering", Body: "Widgets disappear after the page reloads.", Agent: "worker"}),
		forgeIssueKindRow("comment", "`hive-open-issue comment <N> --repo <owner/repo>", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "hi", Agent: "worker"}),
		forgeIssueKindRow("label", "`hive-open-issue ", github.IssueRequest{Kind: "label", Repo: "widgets", Number: 5, Labels: []string{"kind/bug"}, Agent: "worker"}),
		{kind: "pr", served: true, kick: "`hive-open-pr",
			kickOmits: "the Forgejo work-source seam does not name hive-open-pr; a push-capable mode learns it from the lane rules (lane_messages.go)",
			drive: func(t *testing.T) forgeRelayOutcome {
				h := newRelayHarness(t)
				return driveForgeRelay(t, h, h.relay.prDir, goodPR())
			}},
		{kind: "push_branch", served: true, kick: "`hive-push-branch --repo <owner/repo>", drive: func(t *testing.T) forgeRelayOutcome {
			h := newPushHarness(t)
			return driveForgeRelay(t, h.relayHarness, h.relay.pushDir, h.goodPush())
		}},
		{kind: "review record_verdict", served: true, kick: "--record-verdict",
			kickOmits: "the v5 kick does not name hive-review yet; hivecommons/hive#20296 adds it, and should then clear kickOmits here",
			drive: func(t *testing.T) forgeRelayOutcome {
				h := newVerdictHarness(t)
				return driveForgeRelay(t, h.relayHarness, h.relay.reviewDir, h.verdictRequest(t, "reviewer"))
			}},
		{kind: "claim", served: true, kick: "`hive-open-issue claim", drive: func(t *testing.T) forgeRelayOutcome {
			h := newIssueKindsHarness(t)
			return driveForgeRelay(t, h.relayHarness, h.relay.issueDir, github.IssueRequest{Kind: "claim", Repo: "widgets", Number: 5, Agent: "worker"})
		}},
		{kind: "close", served: true, kick: "`hive-open-issue close", drive: func(t *testing.T) forgeRelayOutcome {
			h := newIssueKindsHarness(t)
			return driveForgeRelay(t, h.relayHarness, h.relay.issueDir, github.IssueRequest{Kind: "close", Repo: "widgets", Number: 5, Agent: "worker"})
		}},
		{kind: "edit_pr", served: true, kick: "`hive-open-issue edit-pr", drive: func(t *testing.T) forgeRelayOutcome {
			h := newIssueKindsHarness(t)
			h.openedByRelay(t, "widgets", 5)
			return driveForgeRelay(t, h.relayHarness, h.relay.issueDir, github.IssueRequest{Kind: "edit_pr", Repo: "widgets", Number: 5, Title: "Refreshed", Body: "Updated", Agent: "worker"})
		}},
		forgeReviewPostingRow("approve"),
		forgeReviewPostingRow("request_changes"),
		forgeReviewPostingRow("comment"),
		forgeReviewEventRow("resolve_thread"),
		{kind: "merge", served: true, kick: "`hive-merge", drive: func(t *testing.T) forgeRelayOutcome {
			h := newMergeHarness(t)
			return driveForgeRelay(t, h.relayHarness, h.relay.mergeDir, github.MergeRequest{Repo: "widgets", Number: 8, ExpectSHA: forgeVerdictHead, Agent: "worker"})
		}},
		{kind: "clone", served: true, kick: "`hive-clone --repo <owner/repo> [--pr <N>]`", drive: func(t *testing.T) forgeRelayOutcome {
			h := newCloneHarness(t)
			return driveForgeRelay(t, h.relayHarness, h.relay.cloneDir, goodClone())
		}},
		forgeReadKindRow("pr", "`hive-gh pr view <N> --repo <owner/repo>`", 50),
		forgeReadKindRow("issue", "`hive-gh issue view <N> --repo <owner/repo>`", 3),
		forgeReadKindRow("checks", "`hive-gh pr checks <N> --repo <owner/repo>`", 50),
		forgeReadKindRow("reviews", "`hive-gh pr reviews <N> --repo <owner/repo>`", 50),
		forgeReadKindRow("comments", "`hive-gh issue comments <N> --repo <owner/repo>`", 3),
		forgeReadKindRow("pr-comments", "`hive-gh pr comments <N> --repo <owner/repo>`", 50),
		forgeReadKindRow("run-log", "`hive-gh run view <run-id> --log --repo <owner/repo>`", 5),
		forgeReadKindRow("run-log-failed", "`--log-failed`", 5),
		forgeReadKindRow("job-log", "`hive-gh run view --job <job-id> --log --repo <owner/repo>`", 102),
	}
}

// forgeKickNotServedClauses are the clauses of the kick that say something
// is not served.
func forgeKickNotServedClauses(kick string) []string {
	var out []string
	for _, sentence := range strings.Split(kick, ". ") {
		for _, clause := range strings.Split(sentence, "; ") {
			if strings.Contains(clause, "not served") {
				out = append(out, clause)
			}
		}
	}
	return out
}

func TestForgejoKickMatchesForgeRelays(t *testing.T) {
	kick := scheduler.ForgejoWorkSourceRule()
	notServed := forgeKickNotServedClauses(kick)
	rows := forgeKickParityRows()

	readKinds := map[string]bool{}
	for _, row := range rows {
		if k, ok := strings.CutPrefix(row.kind, "read "); ok {
			readKinds[k] = true
		}
	}
	for k := range forgeReadKinds {
		if !readKinds[k] {
			t.Errorf("read relay serves kind %q, which has no row here: add it and name its hive-gh verb in the Forgejo kick", k)
		}
	}

	for _, row := range rows {
		t.Run(row.kind, func(t *testing.T) {
			got := row.drive(t)
			if row.served {
				if !got.OK || got.rejected {
					t.Fatalf("relay did not serve %s: %+v; if it is no longer served, move this row to rejected and update the Forgejo kick", row.kind, got)
				}
				if row.kickOmits == "" && !strings.Contains(kick, row.kick) {
					t.Errorf("the relay serves %s but the Forgejo kick does not name %s:\n%s", row.kind, row.kick, kick)
				}
				for _, c := range notServed {
					if strings.Contains(c, row.kick) {
						t.Errorf("the relay serves %s but the Forgejo kick says it is not served: %q", row.kind, c)
					}
				}
				return
			}
			if got.OK || !got.rejected || got.Error != row.unsupported {
				t.Fatalf("relay = %+v for %s, want .rejected with %q; if it is served now, move this row to served and name its tool in the Forgejo kick", got, row.kind, row.unsupported)
			}
			said := false
			for _, c := range notServed {
				said = said || strings.Contains(c, row.kick)
			}
			if !said {
				t.Errorf("the relay rejects %s but no \"not served\" clause of the Forgejo kick names %q: %q", row.kind, row.kick, notServed)
			}
		})
	}
}
