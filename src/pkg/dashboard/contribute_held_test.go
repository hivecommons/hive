package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// hivecommons/hive#23609: the Ready-work queue and the assigner share one
// definition of "held".

func heldTestConn(hub *ContributeWSHub) *ContributorConnection {
	c := &ContributorConnection{
		profile:  &ContributorProfile{GitHubUsername: "worker", ContributorID: "c-worker", TrustTier: "contributor"},
		lastPong: time.Now(),
	}
	hub.mu.Lock()
	hub.connections["conn-worker"] = c
	hub.mu.Unlock()
	return c
}

func humanLabeledIssue(number int, title string) map[string]any {
	issue := intgIssue(number, title, "someone", []string{"clubanderson"})
	issue["labels"] = []any{claims.ClaimedByHumanLabel}
	return issue
}

// A human-claimed issue (the hive/claimed-by-human label backed by a person's
// claim in the ledger, or that claim alone) is withheld from the queue with
// its hold, never offerable.
func TestIssueHolds_HumanClaimedIssueNotOfferableInQueue(t *testing.T) {
	hub, s, l := claimsHub(t)
	// #1 wears the label a person's claim left behind; the claim itself is in
	// the ledger, so the issue is held.
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "bob", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 3, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	setStatusIssues(s,
		humanLabeledIssue(1, "a person holds this"),
		intgIssue(2, "free", "someone", nil),
		intgIssue(3, "alice claimed this", "someone", nil),
	)

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	for _, item := range snap.queue {
		if item.Number == 1 || item.Number == 3 {
			t.Fatalf("held issue #%d listed in the ready queue: %+v", item.Number, snap.queue)
		}
	}
	if len(snap.queue) != 1 || snap.queue[0].Number != 2 {
		t.Fatalf("queue = %+v, want only #2", snap.queue)
	}
	for number, want := range map[int]string{1: "bob", 3: "alice"} {
		key := "myorg/repo1#" + itoa(number)
		item, ok := findWithheld(snap.withheld, key)
		if !ok || item.Reason != withheldReasonHumanClaim || !strings.Contains(item.Detail, want) {
			t.Fatalf("withheld row for %s = %+v (found %v), want human_claim naming %q", key, item, ok, want)
		}
	}
}

// A contributor whose top candidate is human-claimed is handed the next
// admissible issue on the same ready.
func TestIssueHolds_SelectTaskSkipsHumanLabeledTopCandidate(t *testing.T) {
	hub, s, l := claimsHub(t)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "bob", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	setStatusIssues(s,
		humanLabeledIssue(1, "a person holds this"),
		intgIssue(2, "free", "someone", nil),
	)
	c := heldTestConn(hub)

	msg := hub.selectTask(c)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("expected #2 (the issue nobody holds), got %+v", msg)
	}
	if got, ok := l.Lookup("myorg/repo1", 1); !ok || got.Holder != "bob" {
		t.Fatalf("human-claimed issue was claimed for the contributor: %+v (found %v)", got, ok)
	}
}

// A claim the ledger refuses at commit (a person's claim the forge shows but
// the enumerator did not) makes the same ready try the next candidate
// instead of answering no_matching_work.
func TestIssueHolds_RefusedAtCommitTriesNextCandidate(t *testing.T) {
	hub, s, l := claimsHub(t)
	setStatusIssues(s,
		intgIssue(1, "assigned on the forge", "someone", nil),
		intgIssue(2, "free", "someone", nil),
	)
	l.SetAdmissionCheck(func(req claims.Request) (string, error) {
		if req.Kind == claims.KindContributor && req.Repo == "myorg/repo1" && req.Issue == 1 {
			return claims.HumanClaimAssignedReason("", "clubanderson"), nil
		}
		return "", nil
	})
	c := heldTestConn(hub)

	msg := hub.selectTask(c)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("expected #2 on the same ready after #1 was refused at commit, got %+v", msg)
	}
	if got, ok := l.Lookup("myorg/repo1", 2); !ok || got.HolderID != "c-worker" {
		t.Fatalf("claim on #2 = %+v (live %v), want the contributor's", got, ok)
	}
}

// The person's claim the gate refused a contributor for is recorded in the
// ledger, so the next ready and the Ready-work queue treat the issue as held
// rather than offering it again (hivecommons/hive#23614 review).
func TestIssueHolds_RefusedAtCommitRecordsPersonsClaim(t *testing.T) {
	hub, s, l := claimsHub(t)
	setStatusIssues(s,
		intgIssue(1, "assigned on the forge", "someone", nil),
		intgIssue(2, "free", "someone", nil),
	)
	l.SetAdmissionCheck(func(req claims.Request) (string, error) {
		if req.Kind == claims.KindContributor && req.Repo == "myorg/repo1" && req.Issue == 1 {
			return claims.HumanClaimAssignedReason("", "clubanderson"), nil
		}
		return "", nil
	})
	c := heldTestConn(hub)

	if msg := hub.selectTask(c); msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("expected #2 after #1 was refused at commit, got %+v", msg)
	}
	got, ok := l.Lookup("myorg/repo1", 1)
	if !ok || got.Kind != claims.KindHuman || got.Holder != "clubanderson" {
		t.Fatalf("ledger claim on #1 = %+v (live %v), want clubanderson's human claim", got, ok)
	}

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	for _, item := range snap.queue {
		if item.Number == 1 {
			t.Fatalf("person-claimed #1 listed in the ready queue after the refusal: %+v", snap.queue)
		}
	}
	item, found := findWithheld(snap.withheld, "myorg/repo1#1")
	if !found || item.Reason != withheldReasonHumanClaim || !strings.Contains(item.Detail, "clubanderson") {
		t.Fatalf("withheld row for #1 = %+v (found %v), want human_claim naming clubanderson", item, found)
	}
	if _, held := hub.issueHolds(nil, time.Now())["myorg/repo1#1"]; !held {
		t.Fatal("assigner would still offer #1 to another contributor")
	}
}

// A hive/claimed-by-human label (beside an assignment) with no live claim in
// the ledger is debris from a claim that ended: #24141's exact shape. The
// ledger is the authority for "is it held", so neither the label nor the
// orphan assignment may keep the issue out of the ready queue or off the
// contributor it is offered to (hivecommons/hive#24141, #24407, #25068).
func TestIssueHolds_StaleHumanLabelDoesNotWithhold(t *testing.T) {
	hub, s, _ := claimsHub(t)
	setStatusIssues(s,
		humanLabeledIssue(1, "a claim that ended"),
		intgIssue(2, "free", "someone", nil),
	)

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	offered := map[int]bool{}
	for _, item := range snap.queue {
		offered[item.Number] = true
	}
	if !offered[1] {
		t.Fatalf("issue #1 with a stale claim label is not offerable: queue=%+v withheld=%+v", snap.queue, snap.withheld)
	}
	for _, item := range snap.withheld {
		if item.Number == 1 {
			t.Fatalf("issue #1 is withheld for a claim the ledger does not hold: %+v", item)
		}
	}
	if msg := hub.selectTask(heldTestConn(hub)); msg == nil || msg.Type != "task_assign" || msg.Number != 1 {
		t.Fatalf("assigner skipped the issue with a stale claim label: %+v", msg)
	}
}

// The public ?withheld=1 queue names the account holding an in-flight issue,
// never the relay session label (hivecommons/hive#23614 review).
func TestIssueHolds_RelayHoldOmitsSessionLabel(t *testing.T) {
	hub, s, _ := claimsHub(t)
	c := heldTestConn(hub)
	c.session = "secret-session"
	c.currentTask = &WSTaskAssign{TaskID: "ct-held", Repo: "myorg/repo1", Number: 1}
	setStatusIssues(s, intgIssue(1, "in flight", "someone", nil))

	snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
	item, ok := findWithheld(snap.withheld, "myorg/repo1#1")
	if !ok || item.Reason != withheldReasonInFlight {
		t.Fatalf("withheld row = %+v (found %v), want in_flight", item, ok)
	}
	if strings.Contains(item.Detail, "secret-session") || !strings.Contains(item.Detail, accountOf(c)) {
		t.Fatalf("detail = %q, want the account without the session label", item.Detail)
	}
}

func TestKickListingDoesNotWithholdTheIssue(t *testing.T) {
	hub, s, l := claimsHub(t)
	if _, ok := l.MarkListed("myorg/repo1", 1, "scanner"); !ok {
		t.Fatal("could not list issue")
	}
	setStatusIssues(s, intgIssue(1, "listed in the kick", "someone", nil))
	if snap := hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll); len(snap.queue) != 1 || len(snap.withheld) != 0 {
		t.Fatalf("queue = %+v withheld = %+v, want issue #1 on offer", snap.queue, snap.withheld)
	}
	// The agent it was listed to takes it: now it is held.
	if _, started, err := l.ClaimOnStart("myorg/repo1", 1, "scanner", false); err != nil || !started {
		t.Fatalf("start = %v, %v", started, err)
	}
	if item, found := findWithheld(hub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll).withheld, "myorg/repo1#1"); !found || item.Reason != withheldReasonInFlight {
		t.Fatalf("claimed issue = %+v (found %v), want in_flight", item, found)
	}
}

func TestContributorIssueActive(t *testing.T) {
	hub := &ContributeWSHub{
		connections: make(map[string]*ContributorConnection),
		leases:      make(map[string]*taskLease),
	}
	now := time.Now()
	const repo = "myorg/repo1"
	conn := heldTestConn(hub)
	conn.mu.Lock()
	conn.currentTask = &WSTaskAssign{Repo: repo, Number: 1, BundleKeys: []string{claims.Key(repo, 2)}}
	conn.mu.Unlock()
	hub.leaseMu.Lock()
	hub.leases["live"] = &taskLease{key: claims.Key(repo, 3), identity: "relay", expiresAt: now.Add(time.Minute)}
	hub.leases["expired"] = &taskLease{key: claims.Key(repo, 4), identity: "relay", expiresAt: now.Add(-time.Minute)}
	hub.leaseMu.Unlock()

	for issue, want := range map[int]bool{1: true, 2: true, 3: true, 4: false, 5: false} {
		if got := hub.ContributorIssueActive(repo, issue, now); got != want {
			t.Errorf("issue #%d active = %v, want %v", issue, got, want)
		}
	}
}

// One issue, one worker (hivecommons/hive#29114): a contributor identity's
// own live claim holds its issue against that identity's next ask as it does
// against everyone else's. One identity runs several relay connections
// (#24315), and its claim says nothing about which of them is working the
// issue, so a second connection asking is handed other work, never the same
// issue a second time. No lease names the issue here: the claim alone holds.
func TestIssueHolds_OwnClaimHoldsAgainstTheHoldersNextAsk(t *testing.T) {
	hub, s, l := claimsHub(t)
	first := heldTestConn(hub)
	identity := identityOf(first)
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 1, Holder: "worker", HolderID: identity, Kind: claims.KindContributor}); err != nil {
		t.Fatal(err)
	}
	setStatusIssues(s,
		intgIssue(1, "the identity already claims this", "someone", nil),
		intgIssue(2, "free", "someone", nil),
	)
	if keys := hub.leasedIssueKeys(time.Now()); keys["myorg/repo1#1"] {
		t.Fatalf("test setup: a lease names #1 (%v); the claim must be the only hold", keys)
	}
	if hold, held := hub.issueHolds(nil, time.Now())["myorg/repo1#1"]; !held || hold != "contributor claim by worker" {
		t.Fatalf("hold on #1 = %q (held %v), want the identity's own claim", hold, held)
	}

	// A second connection of the same identity asks.
	second := &ContributorConnection{profile: first.profile, lastPong: time.Now()}
	hub.mu.Lock()
	hub.connections["conn-worker-2"] = second
	hub.mu.Unlock()
	if identityOf(second) != identity {
		t.Fatalf("test setup: second connection identity %q, want %q", identityOf(second), identity)
	}
	msg := hub.selectTask(second)
	if msg == nil || msg.Type != "task_assign" || msg.Number != 2 {
		t.Fatalf("second connection of the holder was handed %+v, want #2 (not its own claimed #1)", msg)
	}

	// With #2 taken, nothing is left: the claimed #1 is not handed out again.
	third := &ContributorConnection{profile: first.profile, lastPong: time.Now()}
	hub.mu.Lock()
	hub.connections["conn-worker-3"] = third
	hub.mu.Unlock()
	if msg := hub.selectTask(third); msg != nil && msg.Type == "task_assign" {
		t.Fatalf("holder's identity was handed #%d a second time: %+v", msg.Number, msg)
	}
}
