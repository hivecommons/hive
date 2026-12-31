package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

func TestParseHoldUntil(t *testing.T) {
	for note, want := range map[string]string{
		"until #12":        "org/repo#12",
		"until #12 merges": "org/repo#12",
		"Waits for #12 to merge. Then rebase on it.":  "org/repo#12",
		"waiting for PR #12 to be merged":             "org/repo#12",
		"until #12 and other/lib#3 are merged":        "org/repo#12 other/lib#3",
		"until #12, #13 and #14 have merged; no rush": "org/repo#12 org/repo#13 org/repo#14",
		"until #12, then use its helper":              "org/repo#12",
		"until #12 - it has the code this needs":      "org/repo#12",
		// More than the hive can check, or no condition: a person's hold.
		"":                                    "",
		"until the audit is done":             "",
		"until #12 merges and legal agrees":   "",
		"until #12 is reviewed":               "",
		"until #12 or #13 merges":             "",
		"until #12 merges, unless #13 does":   "",
		"Not before Friday; depends on #12.":  "",
		"The hold comes off when #12 merges.": "",
		"see #12":                             "",
	} {
		var got []string
		for _, r := range parseHoldUntil("org/repo", note) {
			got = append(got, r.String())
		}
		if strings.Join(got, " ") != want {
			t.Errorf("parseHoldUntil(%q) = %v, want %q", note, got, want)
		}
	}
}

// The whole life of such a hold on a parked issue: it replaces an older plain
// hold and ends the question, waits while the pull request is open, and the
// blocked sweep lifts it when that merges.
func TestHoldUntilLiftsItselfWhenTheBlockerMerges(t *testing.T) {
	t.Cleanup(func() { forgetBlockedOnSeen("org/repo", 480); forgetBlockedOnSeen("repo", 480) })
	issue := parkedIssue(480, humanComment(60, "maintainer", "/hive hold until #481 merges. <!-- hive:blocked-on pr=org/repo#999 -->"))
	issue.State = "open"
	issue.Labels = []wireLabel{{Name: "needs-human"}, {Name: NeedsDecisionStageLabel}, {Name: "hive-pause/h1"}, {Name: "kind/bug"}}
	blocker := unparkWireIssue{Number: 481, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.postAuthor = "hive[bot]"
	// The prefixed hold label is the hive's own earlier write, which the
	// swap takes off: its label event says so.
	rec.timelines = map[int][]unparkWireTimelineEvent{480: {
		labeledAt(90, "hive[bot]", "hive-pause/h1", time.Now().Add(-time.Minute)),
	}}
	rec.register(blocker)
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetCanonicalHoldLabel("hive-pause/h1")
	c.SetAppBotLogin("hive[bot]")

	res, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil || len(res.Held) != 1 {
		t.Fatalf("sweep = %+v, %v; want one hold", res, err)
	}
	if !slices.Contains(rec.added[480], BlockedLabel) || slices.Contains(rec.added[480], HumanAckLabel) {
		t.Fatalf("added = %v, want blocked and no direction recorded", rec.added[480])
	}
	for _, want := range []string{"needs-human", "hive-pause/h1"} {
		if !strings.Contains(strings.Join(rec.removed[480], " "), want) {
			t.Errorf("removed = %v, want %s off", rec.removed[480], want)
		}
	}
	reply := rec.posted[480][len(rec.posted[480])-1]
	if refs := parseBlockedOnRefs(reply); len(refs) != 1 || refs[0].ref() != "org/repo#481" || refs[0].issue {
		t.Fatalf("reply names %v, want only the pull request the command names:\n%s", refs, reply)
	}

	target := blockedIssueTarget{repo: "org/repo", number: 480, labels: []string{BlockedLabel}, reason: blockedFilterReasonPrefix}
	if r := c.reconcileBlockedTargets(context.Background(), []blockedIssueTarget{target}, nil); r.Unblocked != 0 || r.Errors != 0 {
		t.Fatalf("blocker open: %+v, want the hold kept", r)
	}
	blocker.State, blocker.MergedAt = "closed", unparkNow()
	rec.register(blocker)
	if r := c.reconcileBlockedTargets(context.Background(), []blockedIssueTarget{target}, nil); r.Unblocked != 1 {
		t.Fatalf("blocker merged: %+v, want the hold lifted", r)
	}
	if !slices.Contains(rec.removed[480], BlockedLabel) {
		t.Fatalf("removed = %v, want blocked off", rec.removed[480])
	}
}

// A condition the hive cannot follow leaves the person's hold as it was, and the
// reply says why and how to write one it can.
func TestHoldUntilUnreadableBlockerStaysAPersonsHold(t *testing.T) {
	issue := parkedIssue(482, humanComment(61, "maintainer", "/hive hold until #404"))
	issue.CommentCount = 1
	issue.Labels = []wireLabel{{Name: stagelabels.Actionable.Label()}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.added[482], ","); got != "hold" || len(rec.removed[482]) != 0 {
		t.Fatalf("added %v removed %v, want the plain hold only", rec.added[482], rec.removed[482])
	}
	if reply := rec.posted[482][0]; !strings.Contains(reply, "Hive cannot read #404") || !strings.Contains(reply, "/hive hold until #N") {
		t.Fatalf("reply does not explain itself:\n%s", reply)
	}
}

// A held issue keeps the pull request that closes it from merging, so a hold
// that waits for that pull request would never end (hivecommons/docs#1079).
func TestHoldUntilItsOwnFixIsRefused(t *testing.T) {
	issue := parkedIssue(483, humanComment(62, "maintainer", "/hive hold until #484 merges"))
	issue.CommentCount = 1
	issue.Labels = []wireLabel{{Name: stagelabels.Actionable.Label()}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.register(unparkWireIssue{Number: 484, State: "open", Body: "Fixes #483", PullRequest: &unparkWirePRLink{URL: "x"}})
	c := newTestClient(t, server, "org", []string{"repo"})
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(rec.added[483], BlockedLabel) {
		t.Fatalf("added = %v, want no wait for the issue's own fix", rec.added[483])
	}
	if reply := strings.Join(rec.posted[483], "\n"); !strings.Contains(reply, "#484 closes this issue, and it cannot merge while the issue is on hold") {
		t.Fatalf("reply does not say so:\n%s", reply)
	}
}

// On a pull request the blocked sweep keeps the hold while its target is open,
// although the description has no Depends-on line, and lifts it on merge.
func TestHoldUntilOnPullRequest(t *testing.T) {
	const held, target = "acme/widget#10", "acme/widget#11"
	t.Cleanup(func() { forgetBlockedOnSeen("acme/widget", 10) })
	f := newBPDFake()
	pr := bpdOpenPR("No dependency line here.")
	pr.labels = []string{BlockedLabel}
	pr.comments = []string{renderHoldUntilReply("acme/widget", "maintainer", "until #11", "hive-pause/h1", false, []blockedOnRef{{repo: "acme/widget", number: 11}})}
	f.put(held, pr)
	f.event(held, "labeled", testHiveAppBotLogin)
	f.put(target, bpdOpenPR("the prerequisite"))
	c := f.client(t)

	if res := sweepBPD(t, c); res.Unblocked != 0 || res.Errors != 0 || !issueHasLabel(f.item(held).labels, BlockedLabel) {
		t.Fatalf("target open: %+v, want the hold kept", res)
	}
	it := f.item(target)
	it.state, it.merged = "closed", true
	if res := sweepBPD(t, c); res.Unblocked != 1 || issueHasLabel(f.item(held).labels, BlockedLabel) {
		t.Fatalf("target merged: %+v, want the hold lifted", res)
	}
}

// The hold's marker counts only in a comment the hive wrote: copied by anybody
// else, it lists nothing.
func TestHoldUntilMarkerFromAStrangerListsNothing(t *testing.T) {
	const held = "acme/widget#10"
	f := newBPDFake()
	f.put(held, bpdOpenPR(""))
	f.commentAs(held, holdUntilMarker+"\n"+BlockedOnMarker("acme/widget", 11), "stranger", "NONE")
	c := f.client(t)
	comments, err := c.listIssueComments(context.Background(), "acme", "widget", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.blockedPRHoldTargets(comments); len(got) != 0 {
		t.Fatalf("targets = %v, want none", got)
	}
}

func TestReplacementWordings(t *testing.T) {
	for text, want := range map[string]int{
		"Closing this in favour of #28907. Both have the same chart.": 28907,
		"Closing in favor of #28950, which has merged.":               28950,
		"Replaced by #28950. It has the same files.":                  28950,
		"The helper was replaced by #12's version.":                   0,
		"Replaced by 3 smaller functions.":                            0,
		"Not closing this in favour of #7.":                           0,
	} {
		if got, _ := blockedSuccessorStatement(text); got != want {
			t.Errorf("blockedSuccessorStatement(%q) = %d, want %d", text, got, want)
		}
	}
	c := &Client{}
	by := func(association string) bool {
		_, ok := c.supersededByComment(unparkGHComment("Replaced by #5.", "someone", association), "author")
		return ok
	}
	if by("NONE") || !by("MEMBER") {
		t.Fatal("the new wordings count only from someone who may declare a successor")
	}
}

// The other wordings count in the closed item's own body on every path, as
// "Superseded by #N" always has.
func TestReplacementWordingsInTheClosedItemsOwnBody(t *testing.T) {
	for text, want := range map[string]int{
		"Superseded by #7.":                          7,
		"Replaced by #28950. It has the same files.": 28950,
		"Closing in favour of #28907.":               28907,
		"The helper was replaced by #12's version.":  0,
		"Replaced by 3 smaller functions.":           0,
	} {
		if got, ok := supersededByBody(text); got != want || ok != (want != 0) {
			t.Errorf("supersededByBody(%q) = (%d, %v), want %d", text, got, ok, want)
		}
	}
}

// A condition that names the held item itself is refused, like the other
// conditions the hive cannot follow.
func TestHoldUntilNamingItselfIsRefused(t *testing.T) {
	c := testClient(t, "http://127.0.0.1:1")
	blockers, why, err := c.holdUntilTargets(context.Background(), BlockedRef{Repo: "org/repo", Number: 486}, false, parseHoldUntil("org/repo", "until #486 and #481 merge"))
	if err != nil || len(blockers) != 0 || why != "it names this item itself" {
		t.Fatalf("blockers = %v, why = %q, err = %v; want the item itself refused", blockers, why, err)
	}
}

// A pull request can only wait for pull requests: a hold told to wait for an
// issue stays a person's hold.
func TestHoldUntilOnAPullRequestRefusesAnIssue(t *testing.T) {
	issue := parkedIssue(487, humanComment(63, "maintainer", "/hive hold until #488"))
	issue.CommentCount = 1
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	rec.register(unparkWireIssue{Number: 488, State: "open"})
	c := newTestClient(t, server, "org", []string{"repo"})
	blockers, why, err := c.holdUntilTargets(context.Background(), BlockedRef{Repo: "org/repo", Number: 487}, true, parseHoldUntil("org/repo", "until #488"))
	if err != nil || len(blockers) != 0 || !strings.Contains(why, "#488 is an issue, and a pull request can only wait for pull requests") {
		t.Fatalf("blockers = %v, why = %q, err = %v; want the issue refused", blockers, why, err)
	}
}

func unparkGHComment(body, login, association string) *gh.IssueComment {
	return &gh.IssueComment{Body: &body, User: &gh.User{Login: &login}, AuthorAssociation: &association}
}

// The label swap a `/hive hold until` performs is not held back by the
// stage-label write-back gate. On a repository whose level admits the
// command (an L4 repo with the review opt-in label, where the gate asks L5
// for a stage label), `blocked` must still land and the hold label still
// come off: the ungated reply promises the hive lifts the hold by itself,
// and a gated no-op would leave exactly the stale hold of #29024, under a
// reply that says otherwise.
func TestHoldUntilOnPRWritesPastTheStageLabelGate(t *testing.T) {
	pr := parkedPR(490, "contributor", []string{PRNeedsDecisionStageLabel, "hive-review"},
		humanComment(64, "maintainer", "/hive hold until #491 merges"))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"maintainer": "admin"})
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		LevelFor: func(string) int { return 4 },
	}, ""))
	rec.register(unparkWireIssue{Number: 491, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Held) != 1 {
		t.Fatalf("result = %+v, want one hold", result)
	}
	if !slices.Contains(rec.added[490], BlockedLabel) {
		t.Fatalf("added = %v, want `blocked` on despite the gate", rec.added[490])
	}
	if !slices.Contains(rec.removed[490], "hold") {
		t.Fatalf("removed = %v, want the hold label off", rec.removed[490])
	}
	if reply := rec.posted[490][0]; !strings.Contains(reply, "Hive lifts this hold by itself") {
		t.Fatalf("reply does not promise the lift:\n%s", reply)
	}
}

// A marker any other account writes cannot lift or re-target a
// `/hive hold until` hold on an issue: only the hive's own reply names what
// it waits for, as it already does on the pull-request side. The stranger's
// marker names a closed item, which would release the hold at once.
func TestHoldUntilOnAnIssueIgnoresAStrangersMarker(t *testing.T) {
	t.Cleanup(func() { forgetBlockedOnSeen("org/repo", 492); forgetBlockedOnSeen("repo", 492) })
	const held, blocker, closed = 492, 493, 494
	reply := renderHoldUntilReply("org/repo", "maintainer", "until #493", "hold", false, []blockedOnRef{{repo: "org/repo", number: blocker}})
	issue := unparkWireIssue{
		Number: held, State: "open", User: wireUser{Login: "hive[bot]"},
		Labels: []wireLabel{{Name: BlockedLabel}},
		Comments: []unparkWireComment{
			{ID: 70, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkOld(), UpdatedAt: unparkOld(), HTMLURL: "https://example.test/c/70"},
			{ID: 71, Body: BlockedOnMarker("org/repo", closed), User: wireUser{Login: "stranger"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow(), HTMLURL: "https://example.test/c/71"},
		},
	}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec.register(unparkWireIssue{Number: blocker, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}})
	rec.register(unparkWireIssue{Number: closed, State: "closed"})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	target := blockedIssueTarget{repo: "org/repo", number: held, labels: []string{BlockedLabel}, reason: blockedFilterReasonPrefix}
	if r := c.reconcileBlockedTargets(context.Background(), []blockedIssueTarget{target}, nil); r.Unblocked != 0 || r.Errors != 0 {
		t.Fatalf("stranger's marker named a closed item: %+v, want the hold kept on the hive's own reply", r)
	}
}

// A plain `hold` the hive itself applied — what an earlier, half-failed
// attempt of this same command left behind — comes off with the swap: with
// no hive id configured the label has no prefix to tell it from a person's,
// so the item's label events are read back. A hold a person applied stays,
// and the reply says so.
func TestHoldUntilPlainHoldTheHiveAppliedComesOff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor string
		stays bool
	}{
		{"the hive itself applied it", "hive[bot]", false},
		{"a person applied it", "maintainer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := parkedIssue(495, humanComment(72, "maintainer", "/hive hold until #496"))
			issue.State = "open"
			issue.CommentCount = 1
			issue.Labels = []wireLabel{{Name: stagelabels.Actionable.Label()}, {Name: "hold"}}
			server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
			rec.timelines = map[int][]unparkWireTimelineEvent{495: {
				labeledAt(80, tc.actor, "hold", time.Now()),
			}}
			rec.register(unparkWireIssue{Number: 496, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}})
			c := newTestClient(t, server, "org", []string{"repo"})
			c.SetAppBotLogin("hive[bot]")

			if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(rec.added[495], BlockedLabel) {
				t.Fatalf("added = %v, want blocked", rec.added[495])
			}
			if slices.Contains(rec.removed[495], "hold") != !tc.stays {
				t.Fatalf("removed = %v, want the plain hold %s", rec.removed[495], map[bool]string{true: "kept", false: "off"}[tc.stays])
			}
			reply := rec.posted[495][0]
			if strings.Contains(reply, "was already here and stays") != tc.stays {
				t.Fatalf("reply = %s, want the kept-hold note %v", reply, tc.stays)
			}
		})
	}
}

// The prefixed hold label is decided the same way as the plain one: a person
// can apply `hive-pause/<hive-id>` by hand in the GitHub UI, and only the
// label's event says whose it is. The hive's own write comes off with the
// swap; a person's stays beside `blocked`, and the reply says so.
func TestHoldUntilPrefixedHoldTheHiveAppliedComesOff(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor string
		stays bool
	}{
		{"the hive itself applied it", "hive[bot]", false},
		{"a person applied it by hand", "maintainer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := parkedIssue(497, humanComment(73, "maintainer", "/hive hold until #498"))
			issue.State = "open"
			issue.CommentCount = 1
			issue.Labels = []wireLabel{{Name: stagelabels.Actionable.Label()}, {Name: "hive-pause/h1"}}
			server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
			rec.timelines = map[int][]unparkWireTimelineEvent{497: {
				labeledAt(81, tc.actor, "hive-pause/h1", time.Now()),
			}}
			rec.register(unparkWireIssue{Number: 498, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}})
			c := newTestClient(t, server, "org", []string{"repo"})
			c.SetCanonicalHoldLabel("hive-pause/h1")
			c.SetAppBotLogin("hive[bot]")

			if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(rec.added[497], BlockedLabel) {
				t.Fatalf("added = %v, want blocked", rec.added[497])
			}
			if slices.Contains(rec.removed[497], "hive-pause/h1") != !tc.stays {
				t.Fatalf("removed = %v, want the prefixed hold %s", rec.removed[497], map[bool]string{true: "kept", false: "off"}[tc.stays])
			}
			reply := rec.posted[497][0]
			if strings.Contains(reply, "was already here and stays") != tc.stays {
				t.Fatalf("reply = %s, want the kept-hold note %v", reply, tc.stays)
			}
		})
	}
}

// A block a relay or a person's marker carries after the hive lifted a
// `/hive hold until` hold is not defeated by the ended hold's reply: the
// narrowing to the hive's own reply lasts only while the hold stands, so the
// newer marker wins again and the sweep keeps the new block. Left narrowed,
// the settled blockers of the ended hold would unblock the item on every
// pass.
func TestHoldUntilAnEndedHoldDoesNotDefeatALaterBlock(t *testing.T) {
	t.Cleanup(func() { forgetBlockedOnSeen("org/repo", 499); forgetBlockedOnSeen("repo", 499) })
	const held, settled, open = 499, 500, 501
	reply := renderHoldUntilReply("org/repo", "maintainer", "until #500", "hold", false, []blockedOnRef{{repo: "org/repo", number: settled}})
	issue := unparkWireIssue{
		Number: held, State: "open", User: wireUser{Login: "hive[bot]"},
		Labels: []wireLabel{{Name: BlockedLabel}},
		Comments: []unparkWireComment{
			{ID: 82, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkOld(), UpdatedAt: unparkOld(), HTMLURL: "https://example.test/c/82"},
			{ID: 83, Body: blockedUnblockedMarker + "\nUnblocked: org/repo#" + strconv.Itoa(settled) + " is closed. This issue is actionable again.", User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow(), HTMLURL: "https://example.test/c/83"},
			{ID: 84, Body: BlockedOnMarker("org/repo", open), User: wireUser{Login: "relay"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow(), HTMLURL: "https://example.test/c/84"},
		},
	}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec.register(unparkWireIssue{Number: settled, State: "closed", PullRequest: &unparkWirePRLink{URL: "x"}})
	rec.register(unparkWireIssue{Number: open, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	target := blockedIssueTarget{repo: "org/repo", number: held, labels: []string{BlockedLabel}, reason: blockedFilterReasonPrefix}
	if r := c.reconcileBlockedTargets(context.Background(), []blockedIssueTarget{target}, nil); r.Unblocked != 0 || r.Errors != 0 {
		t.Fatalf("block re-applied after the hold ended: %+v, want the new block kept", r)
	}
}

// An unblocked note only the hive itself wrote ends the hold: one pasted by
// any other account keeps the narrowing on, like a marker pasted by one.
func TestHoldUntilAStrangersUnblockedNoteEndsNothing(t *testing.T) {
	t.Cleanup(func() { forgetBlockedOnSeen("org/repo", 502); forgetBlockedOnSeen("repo", 502) })
	const held, blocker = 502, 503
	reply := renderHoldUntilReply("org/repo", "maintainer", "until #503", "hold", false, []blockedOnRef{{repo: "org/repo", number: blocker}})
	issue := unparkWireIssue{
		Number: held, State: "open", User: wireUser{Login: "hive[bot]"},
		Labels: []wireLabel{{Name: BlockedLabel}},
		Comments: []unparkWireComment{
			{ID: 85, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkOld(), UpdatedAt: unparkOld(), HTMLURL: "https://example.test/c/85"},
			{ID: 86, Body: blockedUnblockedMarker + "\nUnblocked: pasted by a stranger.", User: wireUser{Login: "stranger"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow(), HTMLURL: "https://example.test/c/86"},
		},
	}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec.register(unparkWireIssue{Number: blocker, State: "open", PullRequest: &unparkWirePRLink{URL: "x"}})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	target := blockedIssueTarget{repo: "org/repo", number: held, labels: []string{BlockedLabel}, reason: blockedFilterReasonPrefix}
	if r := c.reconcileBlockedTargets(context.Background(), []blockedIssueTarget{target}, nil); r.Unblocked != 0 || r.Errors != 0 {
		t.Fatalf("stranger's unblocked note: %+v, want the hold still narrowing to the hive's reply", r)
	}
}

// A read GitHub will not reconsider — a 403 no-access, as the successor path
// reads it — cannot become a wait: the command would retry for ever and the
// maintainer's hold never land. It takes the plain-hold path with the hint,
// as a missing item already does.
func TestHoldUntilRefusedReadStaysAPersonsHold(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	c := testClient(t, server.URL)
	blockers, why, err := c.holdUntilTargets(context.Background(), BlockedRef{Repo: "org/repo", Number: 504}, false, parseHoldUntil("org/repo", "until #505"))
	if err != nil || len(blockers) != 0 || !strings.Contains(why, "Hive cannot read #505") {
		t.Fatalf("blockers = %v, why = %q, err = %v; want the refused read answered with the plain-hold hint", blockers, why, err)
	}
}

// `/hive hold until #B` on A while B already holds until #A is refused: both
// would carry `blocked` on an item that is open by construction, so neither
// hold could ever lift.
func TestHoldUntilRefusesAMutualWait(t *testing.T) {
	const a, b = 506, 507
	reply := renderHoldUntilReply("org/repo", "maintainer", "until #506", "hold", false, []blockedOnRef{{repo: "org/repo", number: a}})
	server, rec := newUnparkServer(t, "org", "repo", nil, nil)
	rec.register(unparkWireIssue{Number: b, State: "open", Comments: []unparkWireComment{
		{ID: 87, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkOld(), UpdatedAt: unparkOld(), HTMLURL: "https://example.test/c/87"},
	}})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	blockers, why, err := c.holdUntilTargets(context.Background(), BlockedRef{Repo: "org/repo", Number: a}, false, parseHoldUntil("org/repo", "until #"+strconv.Itoa(b)))
	if err != nil || len(blockers) != 0 || !strings.Contains(why, "already waits for this item") {
		t.Fatalf("blockers = %v, why = %q, err = %v; want the mutual wait refused", blockers, why, err)
	}
}

// An ended hold on the named item does not make a cycle: its reply names
// nothing once the hive's unblocked note postdates it.
func TestHoldUntilAnEndedHoldOnTheTargetIsNoCycle(t *testing.T) {
	const a, b = 508, 509
	reply := renderHoldUntilReply("org/repo", "maintainer", "until #508", "hold", false, []blockedOnRef{{repo: "org/repo", number: a}})
	server, rec := newUnparkServer(t, "org", "repo", nil, nil)
	rec.register(unparkWireIssue{Number: b, State: "open", Comments: []unparkWireComment{
		{ID: 88, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkOld(), UpdatedAt: unparkOld(), HTMLURL: "https://example.test/c/88"},
		{ID: 89, Body: blockedUnblockedMarker + "\nUnblocked: org/repo#" + strconv.Itoa(a) + " is closed. This issue is actionable again.", User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow(), HTMLURL: "https://example.test/c/89"},
	}})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	blockers, why, err := c.holdUntilTargets(context.Background(), BlockedRef{Repo: "org/repo", Number: a}, false, parseHoldUntil("org/repo", "until #"+strconv.Itoa(b)))
	if err != nil || len(blockers) != 1 || why != "" {
		t.Fatalf("blockers = %v, why = %q, err = %v; want the wait accepted", blockers, why, err)
	}
}
