package dashboard

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const baseMoveHead = "abc123"

// baseMovePR is a red pull request of alice's that a worker reported nothing
// to change on. Each test uses a base branch of its own: tips are published
// process-wide.
type baseMovePR struct {
	hub  *ContributeWSHub
	srv  *Server
	base string
}

func newBaseMovePR(t *testing.T) baseMovePR {
	t.Helper()
	hub, srv, store := reworkHub(t)
	simpleMode(srv, true)
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	p := baseMovePR{hub: hub, srv: srv, base: t.Name()}
	pr := github.PullRequest{Repo: "org/r", Number: 1, Author: "alice", HeadSHA: baseMoveHead, BaseRef: p.base, CIStatus: "failure", FailingChecks: []string{"unit"}}
	srv.deps.Scheduler = metricsSchedulerStub{actionable: &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{pr}}}}
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "r", Full: "org/r", OpenPrs: []any{FrontendPR{PullRequest: pr}}}}
	srv.statusMu.Lock()
	srv.status = status
	srv.statusMu.Unlock()
	key := stagelabels.Key("org/r", 1)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:unit")
	store.NoteAuthor(key, "alice")
	store.MarkNudged(key, baseMoveHead, 1, true, time.Now().Add(-time.Hour))
	p.report(t)
	return p
}

// report records the worker's "nothing to change" on the head.
func (p baseMovePR) report(t *testing.T) {
	t.Helper()
	pr, listed := p.srv.listedPR("org/r", 1)
	if !listed {
		t.Fatal("setup: the pull request is not listed")
	}
	seen := clankerLaneHeadSignalsOf(pr)
	if !p.srv.clankerLaneClaims().recordNoWork("org/r", 1, clankerLaneNoWork{HeadSHA: baseMoveHead, Outcome: clankerLaneOutcomeNoWorkNeeded, Seen: &seen}) {
		t.Fatal("setup: record refused")
	}
}

func (p baseMovePR) tip(sha string, red ...string) {
	st := github.StaleRedBaseState{SHA: sha, Red: map[string]bool{}}
	for _, name := range red {
		st.Red[name] = true
	}
	github.PublishBaseTip("org/r", p.base, st)
}

// offersMade gives the pull request its offers for a day, made ago.
func (p baseMovePR) offersMade(t *testing.T, ago time.Duration) {
	t.Helper()
	st := p.srv.clankerLaneClaims()
	rec, ok := st.noWorkAtHead("org/r", 1, baseMoveHead)
	if !ok || !st.changeNoWork("org/r", 1, rec, func(key string, _ clankerLaneNoWork) {
		at := st.now().Add(-ago)
		st.baseOffers = map[string][]time.Time{key: {at, at, at}}
	}) {
		t.Fatal("setup: the offers were not recorded")
	}
}

func (p baseMovePR) offered() bool {
	_, open := p.srv.baseMergeOffered(p.srv.clankerLaneClaims(), "org/r", 1, baseMoveHead)
	return open
}

// The head goes back to its author's own relay, once, for the base merge alone.
// Every other relay still finds it withheld.
func TestAMovedBaseOffersTheHeadToItsAuthorsRelayOnly(t *testing.T) {
	p := newBaseMovePR(t)
	alice := fixConn(p.hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	bob := fixConn(p.hub, "bob", fixCaps(capFixPRInterrupt), time.Now())
	p.tip("base1")
	if msg := p.hub.selectFixTask(alice); msg != nil {
		t.Fatal("handed out although the base has not moved since the report")
	}
	p.tip("base2")
	if msg := p.hub.selectFixTask(bob); msg != nil {
		t.Fatal("another contributor's relay was handed the base merge")
	}
	msg := p.hub.selectFixTask(alice)
	if msg == nil || len(msg.FixPRs) != 1 {
		t.Fatalf("the author's relay got %+v, want the base merge", msg)
	}
	if pr := msg.FixPRs[0]; pr.Reason != baseMergeReason || len(pr.FailingChecks) != 0 || !strings.Contains(msg.Prompt, "merge "+p.base+" into this branch") {
		t.Fatalf("the task is %+v with prompt %q, want the base merge alone", pr, msg.Prompt)
	}
	// Bob finds it withheld while it is out, too.
	if _, held := p.srv.standingNoWork(p.srv.clankerLaneClaims(), "org/r", 1, baseMoveHead); !held {
		t.Fatal("the offer lifted the report for every worker")
	}
	// The same answer again stands, however often the base moves.
	p.report(t)
	p.tip("base3")
	p.offered()
	p.tip("base4")
	if p.offered() {
		t.Fatal("offered a second time after a report on the same head")
	}
}

func TestNoBaseMergeOffer(t *testing.T) {
	for name, tc := range map[string]struct {
		online bool
		red    []string
		edit   func(baseMovePR)
		want   bool
	}{
		"the author's relay is online":   {online: true, want: true},
		"no relay of the author":         {},
		"the check is red on the base":   {online: true, red: []string{"unit"}},
		"another check is red there":     {online: true, red: []string{"lint"}, want: true},
		"the detailed workflow":          {online: true, edit: func(p baseMovePR) { simpleMode(p.srv, false) }},
		"the pull request had its three": {online: true, edit: func(p baseMovePR) { p.offersMade(t, 0) }},
		"its three are a day old":        {online: true, want: true, edit: func(p baseMovePR) { p.offersMade(t, baseMergeDay) }},
	} {
		t.Run(strconv.Quote(name), func(t *testing.T) {
			p := newBaseMovePR(t)
			if tc.online {
				fixConn(p.hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
			}
			if tc.edit != nil {
				tc.edit(p)
			}
			p.tip("base1")
			p.offered()
			p.tip("base2", tc.red...)
			if got := p.offered(); got != tc.want {
				t.Fatalf("offered = %v, want %v", got, tc.want)
			}
		})
	}
}

// The base merge is work of its own, so a trust gate on a head that shows no
// other defect does not take it from the author (hivecommons/hive#28149).
func TestATrustGatedHeadIsStillOfferedTheBaseMerge(t *testing.T) {
	p := newBaseMovePR(t)
	p.hub.stageStore.Observe(stagelabels.Key("org/r", 1), stagelabels.ReturnedToContributor, "author-permission-missing")
	alice := fixConn(p.hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	p.tip("base1")
	p.offered()
	p.tip("base2")
	msg := p.hub.selectFixTask(alice)
	if msg == nil || len(msg.FixPRs) != 1 || msg.FixPRs[0].Reason != baseMergeReason {
		t.Fatalf("the author's relay got %+v, want the base merge", msg)
	}
}

// The tip known when the worker reports is what "moved" is measured from, so a
// base that moves before the row is read again still opens the offer.
func TestABaseMoveRightAfterTheReportIsNotMissed(t *testing.T) {
	p := newBaseMovePR(t)
	alice := fixConn(p.hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	p.tip("base1")
	p.hub.recordFixNoWork(alice, []WSFixPR{{Repo: "org/r", Number: 1, HeadSHA: baseMoveHead}},
		WSMessage{Verdict: completionVerdictNoWorkNeeded, VerdictReason: "it needs a re-run"})
	p.tip("base2")
	if !p.offered() {
		t.Fatal("a base move before the first read after the report opened no offer")
	}
}

// native-queue-policy is often red on a merge commit for its own reasons. That
// does not hold back the offer on a head where only needs-human keeps it red
// (hivecommons/hive#28170).
func TestTheLabelsOwnRedOnTheBaseHoldsBackNoOffer(t *testing.T) {
	const heldBy = "native-queue-policy: Unhandled error: Error: #1 is held by label needs-human; not eligible for admission"
	for message, want := range map[string]bool{heldBy: true, "native-queue-policy: DCO: failure on abc123": false} {
		p := newBaseMovePR(t)
		p.base += message[:26] // its own base branch
		fixConn(p.hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
		status := minimalPayload()
		status.Repos = []FrontendRepo{{Name: "r", Full: "org/r", OpenPrs: []any{FrontendPR{PullRequest: github.PullRequest{Repo: "org/r", Number: 1, Author: "alice",
			HeadSHA: baseMoveHead, BaseRef: p.base, CIStatus: "failure", Labels: []string{"needs-human"},
			FailingChecks: []string{"unit", github.NativeQueuePolicyCheck}, CIFailureAnnotations: message}}}}}
		p.srv.statusMu.Lock()
		p.srv.status = status
		p.srv.statusMu.Unlock()
		p.tip("base1", github.NativeQueuePolicyCheck)
		p.offered()
		p.tip("base2", github.NativeQueuePolicyCheck)
		if got := p.offered(); got != want {
			t.Errorf("%s: offered = %v, want %v", message, got, want)
		}
	}
}
