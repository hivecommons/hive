package dashboard

import (
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#23728: the Ready-work queue is the same for every viewer,
// so a hold the assigner keeps for one contributor never showed there. A
// signed-in contributor must see such a row marked as not offered to them,
// and it must never be their NEXT UP (the top row).

func viewerHoldProfile() *ContributorProfile {
	return &ContributorProfile{GitHubUsername: "hanthor", ContributorID: "c-hanthor", TrustTier: "merger"}
}

// viewerQueueNumbers lists every row's issue number in queue order, held rows included.
func viewerQueueNumbers(items []ReadyQueueItem) []int {
	out := make([]int, 0, len(items))
	for _, it := range items {
		out = append(out, it.Number)
	}
	return out
}

func TestMarkQueueNotOffered_ReclaimCooldownRowMarkedAndNotNextUp(t *testing.T) {
	hub, s := covK2Hub(t)
	twoIssueStatus(s)
	profile := viewerHoldProfile()
	conn := &ContributorConnection{profile: profile, lastPong: time.Now()}
	hub.bookReclaimCooldown(identityOf(conn), "myorg/repo1#10")

	queue := hub.ReadyQueue(readyQueueDefaultLimit)
	if got := viewerQueueNumbers(queue); len(got) != 2 || got[0] != 10 {
		t.Fatalf("shared queue = %v, want [10 20]", got)
	}
	if queue[0].NotOfferedReason != "" {
		t.Fatal("the shared queue must not carry a per-viewer mark")
	}

	marked := hub.markQueueNotOffered(queue, profile, time.Now())
	if got := viewerQueueNumbers(marked); got[0] != 20 || got[1] != 10 {
		t.Fatalf("viewer queue = %v, want [20 10]: a row not offered to the viewer must not be NEXT UP", got)
	}
	if marked[0].NotOfferedReason != "" {
		t.Fatalf("#20 is offered to the viewer, got mark %q", marked[0].NotOfferedReason)
	}
	if marked[1].NotOfferedReason != notOfferedReclaimCooldown || marked[1].NotOfferedDetail == "" {
		t.Fatalf("#10 mark = %q / %q, want %q with detail", marked[1].NotOfferedReason, marked[1].NotOfferedDetail, notOfferedReclaimCooldown)
	}
	until, err := time.Parse(time.RFC3339, marked[1].NotOfferedUntil)
	if err != nil || !until.After(time.Now()) {
		t.Fatalf("not_offered_until = %q, want a future RFC 3339 time", marked[1].NotOfferedUntil)
	}

	// The assigner agrees: the same contributor is handed #20, not #10.
	if msg := hub.selectTask(conn); msg == nil || msg.Type != "task_assign" || msg.Number != 20 {
		t.Fatalf("selectTask = %+v, want #20", msg)
	}

	// Another contributor sees the queue unmarked.
	other := hub.markQueueNotOffered(hub.ReadyQueue(readyQueueDefaultLimit), &ContributorProfile{GitHubUsername: "arteeh", ContributorID: "c-other"}, time.Now())
	for _, it := range other {
		if it.NotOfferedReason != "" {
			t.Fatalf("hold leaked to another contributor: %+v", it)
		}
	}
}

// Reclaim cooldowns are session-scoped: a hold booked for a connected session
// of the viewer's account is shown to the signed-in viewer too.
func TestMarkQueueNotOffered_ConnectedSessionHold(t *testing.T) {
	hub, s := covK2Hub(t)
	twoIssueStatus(s)
	profile := viewerHoldProfile()
	conn := &ContributorConnection{profile: profile, session: "omp", lastPong: time.Now()}
	hub.mu.Lock()
	hub.connections["conn-omp"] = conn
	hub.mu.Unlock()
	hub.bookReclaimCooldown(identityOf(conn), "myorg/repo1#20")

	marked := hub.markQueueNotOffered(hub.ReadyQueue(readyQueueDefaultLimit), profile, time.Now())
	if got := viewerQueueNumbers(marked); got[0] != 10 || got[1] != 20 {
		t.Fatalf("viewer queue = %v, want [10 20]", got)
	}
	if marked[1].NotOfferedReason != notOfferedReclaimCooldown {
		t.Fatalf("#20 mark = %q, want %q", marked[1].NotOfferedReason, notOfferedReclaimCooldown)
	}
}

// A fork-push hold covers the whole repository for that contributor.
func TestMarkQueueNotOffered_RepoPushHoldMarksEveryRow(t *testing.T) {
	hub, s := covK2Hub(t)
	twoIssueStatus(s)
	profile := viewerHoldProfile()
	conn := &ContributorConnection{profile: profile, lastPong: time.Now()}
	if _, booked := hub.bookContributorRepoPushHold(conn, "myorg/repo1", pushHoldReasonFailed, time.Now()); !booked {
		t.Fatal("precondition: push hold not booked")
	}

	marked := hub.markQueueNotOffered(hub.ReadyQueue(readyQueueDefaultLimit), profile, time.Now())
	if len(marked) != 2 {
		t.Fatalf("viewer queue = %v", viewerQueueNumbers(marked))
	}
	for _, it := range marked {
		if it.NotOfferedReason != notOfferedRepoPushHold || it.NotOfferedUntil == "" {
			t.Fatalf("#%d mark = %q until %q, want %q with an end", it.Number, it.NotOfferedReason, it.NotOfferedUntil, notOfferedRepoPushHold)
		}
	}
}

// An anonymous viewer (no profile) gets the shared queue untouched.
func TestMarkQueueNotOffered_NoProfileUnchanged(t *testing.T) {
	hub, s := covK2Hub(t)
	twoIssueStatus(s)
	hub.bookReclaimCooldown("c-hanthor", "myorg/repo1#10")
	marked := hub.markQueueNotOffered(hub.ReadyQueue(readyQueueDefaultLimit), nil, time.Now())
	if got := viewerQueueNumbers(marked); got[0] != 10 || marked[0].NotOfferedReason != "" {
		t.Fatalf("anonymous queue changed: %+v", marked)
	}
}

// hivecommons/hive#23728 item 2: an admission refusal whose reason has not
// changed since the last pass returned before it was counted, so the second
// ready got no_matching_work with an empty filtered map.
func TestSelectTask_UnchangedAdmissionRefusalStillCounted(t *testing.T) {
	hub, s := covK2Hub(t)
	claimedIssueStatus(s)
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		return externalClaim(repo, number), true
	}

	for pass := 1; pass <= 2; pass++ {
		msg := hub.selectTask(claimedIssueConn())
		if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableNoMatchingWork {
			t.Fatalf("pass %d: expected no_matching_work, got %+v", pass, msg)
		}
		if got := msg.Filtered[filterAdmission]; got != 2 {
			t.Fatalf("pass %d: filtered[%s] = %d, want 2 (%v)", pass, filterAdmission, got, msg.Filtered)
		}
	}
}

// The queue card renders the mark and picks NEXT UP from rows the viewer can
// be given, not simply the first row.
func TestQueueCardRendersNotOfferedMark(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`'Not offered to you: '`,
		`q.not_offered_until`,
		`(i===nextIdx)`,
		`!ccQueue[ni].not_offered_reason`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("queue card missing marker %q", want)
		}
	}
}
