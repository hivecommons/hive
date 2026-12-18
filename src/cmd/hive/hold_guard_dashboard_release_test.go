package main

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/holdguard"
)

// dashboardHoldNote is the note the dashboard leaves when a person releases
// a hold (pkg/dashboard renderDashboardActorNote), naming who.
func dashboardHoldNote(who string) string {
	return github.DashboardHoldNoteMarker + "\n" +
		"The Hive App changed labels on this item for a person who acted from the Hive dashboard, so GitHub shows the App as the actor. Who asked (newest first):\n\n" +
		"- Hold released from the Hive dashboard by " + who + ": `hold` removed (2026-10-22 18:19 UTC).\n" +
		"- Hold added from the Hive dashboard by @someone-else: `hold` added (2026-10-22 05:00 UTC)."
}

func dashboardNoteComment(id int, author, body, updatedAt string) map[string]any {
	return map[string]any{
		"id":         id,
		"body":       body,
		"user":       map[string]string{"login": author, "type": "Bot"},
		"created_at": "2026-10-22T05:00:01Z",
		"updated_at": updatedAt,
	}
}

// runDashboardReleaseGuard runs the guard over a PR rebased (force-pushed
// to r1) while held, whose gate label the hive's App then removed at 18:19
// for a dashboard release, with comments on the PR.
func runDashboardReleaseGuard(t *testing.T, comments []map[string]any, authorized []string) (*holdGuardServer, map[string]bool, *holdguard.Store) {
	t.Helper()
	store := newTestHoldGuardStore(t)
	fake := &holdGuardServer{commits: map[int][]map[string]any{
		7: {ghCommit("r1", "mergeraptor[bot]", "chore(deps): update")},
	}}
	fake.timeline = map[int][]map[string]any{
		7: gateLiftTimeline("hold", "kubestellar-hive[bot]", "Bot", "2026-10-22T18:19:00Z"),
	}
	fake.issueComments = map[int][]map[string]any{7: comments}
	client := newHoldGuardClient(t, fake)
	client.SetAppBotLogin("kubestellar-hive[bot]")
	cfg := escalationTestConfig()
	cfg.Dashboard.AuthorizedUsers = authorized
	store.Snapshot("acme/widgets", 7, "c1", []holdguard.Commit{{SHA: "c1", Author: "mergeraptor[bot]"}})

	got := enforceHoldGuard(context.Background(), cfg, client, client,
		actionableWith(github.PullRequest{Repo: "widgets", Number: 7, Author: "mergeraptor[bot]", HeadSHA: "r1"}), discardLogger())
	return fake, got, store
}

// #20450: a hold released from the dashboard by a trusted merger after the
// current head arrived is that person's lift, not the hive's: no re-hold.
func TestEnforceHoldGuardDashboardReleaseByTrustedMergerAcceptsCurrentHead(t *testing.T) {
	for _, who := range []string{"[clubanderson](https://github.com/clubanderson)", "@clubanderson", "`custom:ops-1` (no linked GitHub login)"} {
		t.Run(who, func(t *testing.T) {
			fake, got, store := runDashboardReleaseGuard(t,
				[]map[string]any{dashboardNoteComment(1, "kubestellar-hive[bot]", dashboardHoldNote(who), "2026-10-22T18:19:03Z")},
				[]string{"owner-person:owner", "clubanderson:merger", "custom:ops-1:merger"})
			if got["widgets/7"] {
				t.Fatalf("dashboard release by a trusted merger must reopen the merge lanes, got %v", got)
			}
			if len(fake.comments)+len(fake.labels) != 0 {
				t.Fatalf("dashboard release by a trusted merger must not comment or re-hold, saw %v / %v", fake.comments, fake.labels)
			}
			if _, ok := store.Recorded("acme/widgets", 7); ok {
				t.Fatal("dashboard release by a trusted merger must clear the snapshot")
			}
		})
	}
}

// #20450: the note counts only on a comment the hive's App wrote, at the
// release, naming a trusted merger. Every other case still fails closed.
func TestEnforceHoldGuardDashboardReleaseFailsClosed(t *testing.T) {
	authorized := []string{"owner-person:owner", "clubanderson:merger", "reader:read"}
	cases := map[string][]map[string]any{
		"forged note on a non-App comment": {
			dashboardNoteComment(1, "mergeraptor[bot]", dashboardHoldNote("@clubanderson"), "2026-10-22T18:19:03Z"),
		},
		"forged note by a person": {
			dashboardNoteComment(1, "contributor", dashboardHoldNote("@clubanderson"), "2026-10-22T18:19:03Z"),
		},
		"note names an untrusted actor": {
			dashboardNoteComment(1, "kubestellar-hive[bot]", dashboardHoldNote("@reader"), "2026-10-22T18:19:03Z"),
		},
		"note names an actor outside the allowlist": {
			dashboardNoteComment(1, "kubestellar-hive[bot]", dashboardHoldNote("@stranger"), "2026-10-22T18:19:03Z"),
		},
		"note names the hive owner without an identity": {
			dashboardNoteComment(1, "kubestellar-hive[bot]", dashboardHoldNote("the hive owner"), "2026-10-22T18:19:03Z"),
		},
		"note written before the release": {
			dashboardNoteComment(1, "kubestellar-hive[bot]", dashboardHoldNote("@clubanderson"), "2026-10-22T18:18:00Z"),
		},
		"note written long after the release": {
			dashboardNoteComment(1, "kubestellar-hive[bot]", dashboardHoldNote("@clubanderson"), "2026-10-22T18:30:00Z"),
		},
		"no note": nil,
	}
	for name, comments := range cases {
		t.Run(name, func(t *testing.T) {
			fake, got, _ := runDashboardReleaseGuard(t, comments, authorized)
			if !got["widgets/7"] {
				t.Fatalf("hive lift without a trusted dashboard record must still be re-review-gated, got %v", got)
			}
			if len(fake.comments) != 1 || len(fake.labels) != 1 || fake.labels[0] != holdguard.ReHoldLabel {
				t.Fatalf("comments=%v labels=%v, want normal holdguard re-hold", fake.comments, fake.labels)
			}
		})
	}
}
