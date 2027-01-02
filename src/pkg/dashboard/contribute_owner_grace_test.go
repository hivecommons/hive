package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An issue an owner filed moments ago is withheld from the contributor lane
// (selectTask and the Ready queue share the admission), and offered once the
// hold clears (hivecommons/hive#18898).
func TestOwnerGraceWithholdsFreshOwnerIssueFromContributors(t *testing.T) {
	hub, server := covK2Hub(t)
	var holdReasons = map[int]string{1: "owner grace: filed by andy 2m ago; contributor claims wait 15m unless a person adds `help wanted`"}
	var seenCreated []time.Time
	server.deps.ContributorHold = func(repo string, number int, createdAt time.Time) string {
		seenCreated = append(seenCreated, createdAt)
		return holdReasons[number]
	}

	created := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	fresh := intgIssue(1, "owner filed", "andy", nil)
	fresh["created_at"] = created
	other := intgIssue(2, "someone else's", "stranger", nil)
	setStatusIssues(server, fresh, other)

	queue := hub.ReadyQueue(readyQueueDefaultLimit)
	if len(queue) != 1 || queue[0].Number != 2 {
		t.Fatalf("owner-filed issue inside the grace must stay out of the ReadyQueue, got %+v", queue)
	}
	conn := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	task := hub.selectTask(conn)
	if task == nil || task.Type != "task_assign" || task.Number != 2 {
		t.Fatalf("selectTask must skip the grace-held issue, got %+v", task)
	}
	sawCreated := false
	for _, c := range seenCreated {
		if !c.IsZero() && c.Format(time.RFC3339) == created {
			sawCreated = true
		}
	}
	if !sawCreated {
		t.Fatalf("the hook must receive the issue's created_at; saw %v", seenCreated)
	}

	// Revoke the grant's lease and claim: the Ready queue reads them as holds
	// (issueHolds, hivecommons/hive#23609), and this step is about the grace.
	releaseTestGrant(hub, conn, task)

	// The hold lapses (grace elapsed or a person added help wanted): offered.
	holdReasons = map[int]string{}
	queue = hub.ReadyQueue(readyQueueDefaultLimit)
	if len(queue) != 2 {
		t.Fatalf("after the hold clears both issues are offered, got %+v", queue)
	}
}

func TestOwnerGraceWithheldRowCarriesTheReason(t *testing.T) {
	d := contributorAdmissionDecision{reason: contributorAdmissionReasonOwnerGrace, detail: "owner grace: filed by andy 2m ago"}
	item := withheldFromAdmissionDecision(withheldCandidate{repoFull: "o/r"}, d)
	if item.Reason != contributorAdmissionReasonOwnerGrace || !strings.HasPrefix(item.Detail, "owner grace: ") {
		t.Fatalf("withheld item = %+v, want owner_grace with the forge's sentence", item)
	}
}

// The board half of the grace (hivecommons/hive#29462): a row the ladder
// withholds for owner_grace carries the window's deadline — created_at plus
// the configured contributor grace, not a constant duplicated client-side —
// and no other withheld reason does.
func TestOwnerGraceWithheldRowCarriesTheGraceDeadline(t *testing.T) {
	_, s := covK2Hub(t)
	// Claims on, so the claimed sibling issue is withheld as issue_claim the
	// way it is on a live board (the grace itself needs no claims).
	s.deps.Config.Governor.Claims.Enabled = true
	s.deps.ContributorHold = func(repo string, number int, createdAt time.Time) string {
		if number == 1 {
			return "owner grace: filed by andy 2m ago; contributor claims wait 15m unless a person adds `help wanted`"
		}
		return ""
	}
	expires := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	created := time.Now().Add(-2 * time.Minute).UTC()
	fresh := intgIssue(1, "owner filed", "andy", nil)
	fresh["created_at"] = created.Format(time.RFC3339)
	claimed := intgIssue(2, "claimed by a contributor", "bob", nil)
	claimed["claimed_by"] = "Karibhou"
	claimed["claim_expires_at"] = expires
	plain := intgIssue(3, "someone else's", "stranger", nil)
	setStatusIssues(s, fresh, claimed, plain)

	caption := "Triaged and eligible; waiting for the scanner to pick it up"
	noCreated := created.Add(-2 * time.Minute)
	items := []StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 1, Stage: stagelabels.Actionable.Number(), CreatedAt: &created, Caption: caption, Actor: "scanner"},
		{Kind: "issue", Repo: "myorg/repo1", Number: 2, Stage: stagelabels.Actionable.Number(), CreatedAt: &noCreated, Caption: caption, Actor: "scanner"},
		{Kind: "issue", Repo: "myorg/repo1", Number: 3, Stage: stagelabels.Actionable.Number(), Caption: caption, Actor: "scanner"},
	}
	s.stageTrackerApplyWithheld(items, s.status, func(r string) string { return r })

	// Default window: the deadline is created_at + DefaultContributorGrace.
	if items[0].Withheld == nil || items[0].Withheld.Reason != contributorAdmissionReasonOwnerGrace {
		t.Fatalf("#1 withheld = %+v, want the owner_grace refusal", items[0].Withheld)
	}
	if want := created.Add(config.DefaultContributorGrace).UTC().Format(time.RFC3339); items[0].Withheld.Until != want {
		t.Fatalf("#1 until = %q, want the created_at + default grace deadline %q", items[0].Withheld.Until, want)
	}
	// Only owner_grace carries a deadline: a claimed row is withheld without one.
	if items[1].Withheld == nil || items[1].Withheld.Reason != contributorAdmissionReasonIssueClaim {
		t.Fatalf("#2 withheld = %+v, want the issue_claim refusal", items[1].Withheld)
	}
	if items[1].Withheld.Until != "" {
		t.Fatalf("#2 until = %q, want empty: the deadline is the grace's alone", items[1].Withheld.Until)
	}
	// An offerable row is not withheld at all.
	if items[2].Withheld != nil {
		t.Fatalf("#3 (offerable) wrongly withheld: %+v", items[2].Withheld)
	}

	// A configured window moves the deadline with it: the row exposes the
	// setting's own deadline, never a client-side copy of the default.
	s.deps.Config.Governor.Claims.ContributorGraceS = 300
	items = []StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 1, Stage: stagelabels.Actionable.Number(), CreatedAt: &created, Caption: caption, Actor: "scanner"},
	}
	s.stageTrackerApplyWithheld(items, s.status, func(r string) string { return r })
	if want := created.Add(5 * time.Minute).UTC().Format(time.RFC3339); items[0].Withheld.Until != want {
		t.Fatalf("#1 until = %q, want the created_at + configured grace deadline %q", items[0].Withheld.Until, want)
	}

	// A row without created_at cannot name the deadline; the chip stays off.
	items = []StageTrackerItem{
		{Kind: "issue", Repo: "myorg/repo1", Number: 1, Stage: stagelabels.Actionable.Number(), Caption: caption, Actor: "scanner"},
	}
	s.stageTrackerApplyWithheld(items, s.status, func(r string) string { return r })
	if items[0].Withheld == nil || items[0].Withheld.Until != "" {
		t.Fatalf("#1 without created_at: withheld = %+v, want the refusal and no deadline", items[0].Withheld)
	}
}
