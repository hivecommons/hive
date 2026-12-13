package github

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestParentMarker_RoundTrip(t *testing.T) {
	body := withParentMarker("Child body.\n", "", 12361)
	if !strings.HasSuffix(body, ParentMarker(12361)) || !strings.Contains(body, "Child body.") {
		t.Fatalf("body = %q", body)
	}
	if ParseParentMarker(body) != 12361 {
		t.Fatalf("parse = %d", ParseParentMarker(body))
	}
	if again := withParentMarker(body, "", 12361); again != body {
		t.Fatalf("marker must not repeat: %q", again)
	}
	if withParentMarker("x", "", 0) != "x" || ParseParentMarker("no marker") != 0 {
		t.Fatal("zero parent / absent marker must be no-ops")
	}
	if ParseParentMarker("<!-- hive:parent #42 -->") != 42 {
		t.Fatal("hash-prefixed marker must parse")
	}
}

func TestChildrenOf_SummaryThenLedgerAndMarkerFallback(t *testing.T) {
	open := map[int]*gh.Issue{
		1: {Number: gh.Ptr(1)},
		2: {Number: gh.Ptr(2), Body: gh.Ptr("work\n\n" + ParentMarker(1))},
		9: {Number: gh.Ptr(9)},
	}
	ledger := map[string]SplitParent{
		splitParentKey("acme/widgets", 3): {Parent: 1},
		splitParentKey("acme/widgets", 4): {Parent: 1},
		splitParentKey("acme/widgets", 5): {Parent: 9},
		splitParentKey("acme/other", 6):   {Parent: 1},
	}
	summaries := map[int]IssueChildren{1: {Total: 4, Completed: 4}}

	if got := childrenOf("acme/widgets", 1, summaries, ledger, open, nil); got == nil || *got != (IssueChildren{Total: 4, Completed: 4}) {
		t.Fatalf("summary must win: %+v", got)
	}
	// No summary: ledger children 3 and 4 (closed: absent from the snapshot)
	// plus body-marked open child 2; the other repo's #6 is ignored.
	got := childrenOf("acme/widgets", 1, nil, ledger, open, nil)
	if got == nil || *got != (IssueChildren{Total: 3, Completed: 2}) {
		t.Fatalf("fallback = %+v", got)
	}
	if got.Open() != 1 || got.AllClosed() {
		t.Fatalf("open=%d allClosed=%v", got.Open(), got.AllClosed())
	}
	if childrenOf("acme/widgets", 2, nil, ledger, open, nil) != nil {
		t.Fatal("a leaf has no children")
	}
	if got := splitChildrenOf(ledger, "ACME/Widgets", 1); len(got) != 2 || got[0] != (ChildRef{Number: 3}) || got[1] != (ChildRef{Number: 4}) {
		t.Fatalf("splitChildrenOf = %v", got)
	}
}

func TestDecomposedParentCloseComment(t *testing.T) {
	got := decomposedParentCloseComment([]ChildRef{{Number: 3}, {Number: 4}, {Number: 5}}, map[ChildRef]int{{Number: 3}: 30, {Number: 5}: 50})
	if !strings.HasPrefix(got, parentAutoCloseMarker) {
		t.Fatalf("missing marker: %q", got)
	}
	if !strings.Contains(got, "All children delivered: #3 → PR #30, #4, #5 → PR #50.") {
		t.Fatalf("comment = %q", got)
	}
}

func parentInput(children *IssueChildren, labels ...string) Issue {
	return Issue{Repo: "acme/widgets", Number: 7, Labels: labels, Children: children}
}

func TestSyncIssueStageLabels_ClosesParentWhenAllChildrenClosed(t *testing.T) {
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	key := stagelabels.Key("acme/widgets", 7)
	store.Observe(key, stagelabels.Actionable, "actionable")

	fake.mu.Lock()
	fake.subIssues[7] = []subIssueRef{{Number: 3, State: "closed"}, {Number: 4, State: "closed"}}
	fake.closers[3] = 30
	fake.closers[4] = 40
	fake.mu.Unlock()

	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(&IssueChildren{Total: 2, Completed: 2}, stagelabels.Actionable.Label(), stagelabels.StalledLabel, "enhancement")})
	res := syncSeeded(t, fake, c, result, store, stageNow())

	if res.ParentsClosed != 1 || res.ParentsAwaitingChildren != 0 {
		t.Fatalf("result = %+v", res)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if reason, ok := fake.closed[7]; !ok || reason != IssueStateReasonCompleted {
		t.Fatalf("parent not closed as completed: %v %q", ok, reason)
	}
	// The close path's best-effort removal of the reporter-confirmation
	// label follows the two stage labels.
	if got := strings.Join(fake.removed[7], ","); !strings.HasPrefix(got, stagelabels.Actionable.Label()+","+stagelabels.StalledLabel) {
		t.Fatalf("removed = %v", fake.removed[7])
	}
	if len(fake.added[7]) != 0 {
		t.Fatalf("no label must be added to a closed parent: %v", fake.added[7])
	}
	if len(fake.commentBodies[7]) != 1 || !strings.Contains(fake.commentBodies[7][0], "All children delivered: #3 → PR #30, #4 → PR #40.") {
		t.Fatalf("comments = %q", fake.commentBodies[7])
	}
	if _, ok := store.Get(key); ok {
		t.Fatal("closed parent must be forgotten by the store")
	}
}

func TestSyncIssueStageLabels_ParentWithOpenChildNeverStalls(t *testing.T) {
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	now := stageNow()
	store := stagelabels.NewStore("", func() time.Time { return now })
	key := stagelabels.Key("acme/widgets", 7)
	// Entered 010 three days ago: well past the actionable dwell.
	store.Observe(key, stagelabels.Actionable, "actionable")
	now = now.Add(72 * time.Hour)

	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(&IssueChildren{Total: 2, Completed: 1}, stagelabels.Actionable.Label(), stagelabels.StalledLabel)})
	res := syncSeeded(t, fake, c, result, store, now)

	if res.ParentsClosed != 0 || res.ParentsAwaitingChildren != 1 {
		t.Fatalf("result = %+v", res)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, closed := fake.closed[7]; closed {
		t.Fatal("parent with an open child must not be closed")
	}
	if got := strings.Join(fake.removed[7], ","); got != stagelabels.StalledLabel {
		t.Fatalf("existing stage/stalled must come off and nothing else: removed = %v", fake.removed[7])
	}
	if len(fake.added[7]) != 0 || fake.comments[7] != 0 {
		t.Fatalf("stage untouched, no comment: added=%v comments=%d", fake.added[7], fake.comments[7])
	}
	if rec, ok := store.Get(key); !ok || rec.Stage != stagelabels.Actionable || !strings.Contains(rec.Reason, "waiting on 1 open child") {
		t.Fatalf("record = %+v", rec)
	}
}

func TestSyncIssueStageLabels_ParentSnapshotLagsOpenChild(t *testing.T) {
	// The summary says all closed but the live sub-issue list still has an
	// open child (a reopen the list payload has not caught up with): the
	// parent stays open and is not stalled.
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	fake.mu.Lock()
	fake.subIssues[7] = []subIssueRef{{Number: 3, State: "closed"}, {Number: 4, State: "open"}}
	fake.mu.Unlock()

	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(&IssueChildren{Total: 2, Completed: 2}, stagelabels.Actionable.Label())})
	res := syncSeeded(t, fake, c, result, store, stageNow())
	if res.ParentsClosed != 0 || res.ParentsAwaitingChildren != 1 {
		t.Fatalf("result = %+v", res)
	}
	writes := fake.writes()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, closed := fake.closed[7]; closed || fake.comments[7] != 0 || writes != 0 {
		t.Fatalf("no close, comment or write expected: closed=%v comments=%d writes=%d", closed, fake.comments[7], writes)
	}
}

func TestSyncIssueStageLabels_ParentLedgerFallbackClose(t *testing.T) {
	resetParentReopenCacheForTest(t)
	// No native sub-issue list (the link failed at create time): the ledger
	// names the children and each is read live.
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	prev := SplitParentsPath
	SplitParentsPath = filepath.Join(t.TempDir(), "split-parents.json")
	t.Cleanup(func() { SplitParentsPath = prev })
	for _, child := range []int{3, 4} {
		if err := RecordSplitParent("", "acme/widgets", child, 7, "scanner"); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.closed[3] = IssueStateReasonCompleted
	fake.closed[4] = "not_planned"
	fake.closers[3] = 30
	fake.mu.Unlock()

	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(&IssueChildren{Total: 2, Completed: 2}, stagelabels.Actionable.Label())})
	res := syncSeeded(t, fake, c, result, store, stageNow())
	if res.ParentsClosed != 1 {
		t.Fatalf("result = %+v", res)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.closed[7] != IssueStateReasonCompleted {
		t.Fatalf("closed = %v", fake.closed)
	}
	if len(fake.commentBodies[7]) != 1 || !strings.Contains(fake.commentBodies[7][0], "All children delivered: #3 → PR #30, #4.") {
		t.Fatalf("comments = %q", fake.commentBodies[7])
	}
}

func TestSyncIssueStageLabels_NoChildrenUnchanged(t *testing.T) {
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)

	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(nil, stagelabels.Actionable.Label())})
	res := syncSeeded(t, fake, c, result, store, stageNow())
	writes := fake.writes()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if res.ParentsClosed != 0 || res.ParentsAwaitingChildren != 0 || writes != 0 || len(fake.closed) != 0 || fake.comments[7] != 0 {
		t.Fatalf("leaf issue must be untouched: res=%+v writes=%d closed=%v", res, writes, fake.closed)
	}
}

func TestAnnotateIssueChildren_SetsParentsOnly(t *testing.T) {
	actionable := []Issue{{Repo: "acme/widgets", Number: 1}, {Repo: "acme/widgets", Number: 2}}
	details := []RepoWorkIssue{{Repo: "acme/widgets", Number: 3}, {Repo: "acme/widgets"}}
	summaries := map[int]IssueChildren{1: {Total: 2, Completed: 1}, 3: {Total: 1, Completed: 1}}
	annotateIssueChildren("acme/widgets", summaries, nil, nil, nil, actionable, details)
	if actionable[0].Children == nil || actionable[0].Children.Total != 2 || actionable[1].Children != nil {
		t.Fatalf("actionable = %+v", actionable)
	}
	if details[0].Children == nil || !details[0].Children.AllClosed() || details[1].Children != nil {
		t.Fatalf("details = %+v", details)
	}
	row := repoWorkIssueFromIssue(actionable[0], workBucketClaimed, "x")
	if row.Children != actionable[0].Children {
		t.Fatal("repoWorkIssueFromIssue must carry Children")
	}
	in := IssueStageInputs(&ActionableResult{Issues: IssueResultFromItems(actionable)})
	if in[0].Children == nil || in[1].Children != nil {
		t.Fatalf("inputs = %+v", in)
	}
}

func TestEnumerateActionable_SubIssueSummaryBecomesChildren(t *testing.T) {
	org, repo := "org", "repo"
	issues := []wireIssue{
		{Number: 40, Title: "parent, one child open", User: wireUser{"u"}, CreatedAt: hoursAgo(1), SubIssuesSummary: &IssueChildren{Total: 2, Completed: 1}},
		{Number: 41, Title: "parent, all done", User: wireUser{"u"}, CreatedAt: hoursAgo(1), SubIssuesSummary: &IssueChildren{Total: 3, Completed: 3}},
		{Number: 42, Title: "leaf with empty block", User: wireUser{"u"}, CreatedAt: hoursAgo(1), SubIssuesSummary: &IssueChildren{}},
		{Number: 43, Title: "leaf", User: wireUser{"u"}, CreatedAt: hoursAgo(1)},
	}
	server := httptest.NewServer(buildMux(t, org, repo, issues, nil))
	defer server.Close()

	c := newTestClient(t, server, org, []string{repo})
	result, err := c.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	byNumber := map[int]Issue{}
	for _, is := range result.Issues.Items {
		byNumber[is.Number] = is
	}
	if got := byNumber[40].Children; got == nil || *got != (IssueChildren{Total: 2, Completed: 1}) {
		t.Errorf("#40 children = %+v", got)
	}
	if got := byNumber[41].Children; got == nil || !got.AllClosed() {
		t.Errorf("#41 children = %+v, want all closed", got)
	}
	if byNumber[42].Children != nil || byNumber[43].Children != nil {
		t.Errorf("leaves must carry no children: %+v / %+v", byNumber[42].Children, byNumber[43].Children)
	}
}

// resetParentReopenCacheForTest clears the process-global reopen-verdict
// cache now and again when the test ends, so a "kept open" verdict one test
// caches for acme/widgets#7 cannot veto the close another test expects.
func resetParentReopenCacheForTest(t *testing.T) {
	t.Helper()
	clear := func() {
		parentReopenMu.Lock()
		parentReopenCache = map[string]parentReopenVerdict{}
		parentReopenMu.Unlock()
		checklistTickMu.Lock()
		checklistTickSeen = map[string]int{}
		checklistTickMu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func timelineEvent(event, actor, actorType, body, at string) map[string]any {
	return map[string]any{"event": event, "created_at": at, "body": body, "actor": map[string]any{"login": actor, "type": actorType}}
}

// runParentSweep sweeps one all-children-closed parent #7 and reports
// whether it was closed and how many timeline reads it cost.
func runParentSweep(t *testing.T, policy func(string) string, timeline []map[string]any, labels ...string) (closed bool, res IssueStageResult, timelineGets int) {
	t.Helper()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetIssueStageLabels(func() IssueStagePolicy { return IssueStagePolicy{Enabled: true, ParentAutoClose: policy} })
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.subIssues[7] = []subIssueRef{{Number: 3, State: "closed"}, {Number: 4, State: "closed"}}
	fake.timelines = map[int][]map[string]any{7: timeline}
	fake.mu.Unlock()
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(&IssueChildren{Total: 2, Completed: 2}, append([]string{stagelabels.Actionable.Label()}, labels...)...)})
	res = syncSeeded(t, fake, c, result, store, stageNow())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, closed = fake.closed[7]
	return closed, res, fake.timelineGets
}

func TestParentAutoClose_HiveCreatedParentStillCloses(t *testing.T) {
	closed, res, _ := runParentSweep(t, nil, nil)
	if !closed || res.ParentsClosed != 1 {
		t.Fatalf("default policy must still close a plain decomposed parent: closed=%v res=%+v", closed, res)
	}
}

func TestParentAutoClose_EpicLabelledParentStaysOpen(t *testing.T) {
	for _, label := range []string{"EPIC", "epic"} {
		closed, res, gets := runParentSweep(t, nil, nil, label)
		if closed || res.ParentsClosed != 0 {
			t.Fatalf("%s-labelled parent with all children closed must stay open: closed=%v res=%+v", label, closed, res)
		}
		if gets != 0 {
			t.Fatalf("label exemption must not cost a timeline read, got %d", gets)
		}
	}
}

func TestParentAutoClose_EpicsTooOptInCloses(t *testing.T) {
	closed, _, _ := runParentSweep(t, func(string) string { return "epics_too" }, nil, "EPIC")
	if !closed {
		t.Fatal("epics_too must let an epic-labelled parent close")
	}
}

func TestParentAutoClose_ConfigOffNeverCloses(t *testing.T) {
	closed, _, gets := runParentSweep(t, func(string) string { return "false" }, nil)
	if closed || gets != 0 {
		t.Fatalf("parent_autoclose=false must not close (closed=%v gets=%d)", closed, gets)
	}
}

func TestParentAutoClose_HumanReopenedParentNeverReclosed(t *testing.T) {
	timeline := []map[string]any{
		timelineEvent("closed", "hive[bot]", "Bot", "", "2026-10-19T10:00:00Z"),
		timelineEvent("commented", "hive[bot]", "Bot", parentAutoCloseMarker+"\nAll children delivered", "2026-10-19T10:00:01Z"),
		timelineEvent("reopened", "maintainer", "User", "", "2026-10-19T11:00:00Z"),
	}
	// Even with epics_too: a reopen outranks every config value.
	for _, policy := range []func(string) string{nil, func(string) string { return "epics_too" }} {
		closed, res, _ := runParentSweep(t, policy, timeline)
		if closed || res.ParentsClosed != 0 {
			t.Fatalf("a parent a person reopened after a hive auto-close must stay open: closed=%v res=%+v", closed, res)
		}
	}
}

func TestParentAutoClose_ReopenWithoutCommentStillRespected(t *testing.T) {
	timeline := []map[string]any{
		timelineEvent("closed", "hive[bot]", "Bot", "", "2026-10-19T10:00:00Z"),
		timelineEvent("reopened", "maintainer", "User", "", "2026-10-19T11:00:00Z"),
	}
	if closed, _, _ := runParentSweep(t, nil, timeline); closed {
		t.Fatal("reopen after a bot close must be respected even when the close comment is missing")
	}
}

func TestParentAutoClose_ReopenBeforeAnyAutoCloseDoesNotBlock(t *testing.T) {
	timeline := []map[string]any{
		timelineEvent("closed", "maintainer", "User", "", "2026-10-01T10:00:00Z"),
		timelineEvent("reopened", "maintainer", "User", "", "2026-10-02T10:00:00Z"),
	}
	if closed, _, _ := runParentSweep(t, nil, timeline); !closed {
		t.Fatal("a reopen that precedes any hive auto-close is not a veto")
	}
}

func TestParentAutoClose_NegativeVerdictCachedPerParent(t *testing.T) {
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	for i := 0; i < 3; i++ {
		if by, kept := c.parentKeptOpenBy(context.Background(), "acme", "widgets", 7, nil); kept || by != "" {
			t.Fatalf("no reopen expected, got %q", by)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.timelineGets != 1 {
		t.Fatalf("timeline reads = %d, want 1 (cached)", fake.timelineGets)
	}
}

func TestParentAutoClose_PartiallyAddressedParentStaysOpen(t *testing.T) {
	for _, label := range []string{stagelabels.PartiallyAddressedLabel, "HIVE/PARTIALLY-ADDRESSED"} {
		closed, res, gets := runParentSweep(t, nil, nil, label)
		if closed || res.ParentsClosed != 0 {
			t.Fatalf("%s-labelled parent with all children closed must stay open: closed=%v res=%+v", label, closed, res)
		}
		if gets != 0 {
			t.Fatalf("label exemption must not cost a timeline read, got %d", gets)
		}
	}
}

func TestParentAutoClose_ProposalUmbrellaParentStaysOpen(t *testing.T) {
	for _, label := range []string{"proposal", "kind/proposal", "rfc", "kind/design"} {
		closed, res, gets := runParentSweep(t, nil, nil, label)
		if closed || res.ParentsClosed != 0 {
			t.Fatalf("%s-labelled parent with all children closed must stay open: closed=%v res=%+v", label, closed, res)
		}
		if gets != 0 {
			t.Fatalf("label exemption must not cost a timeline read, got %d", gets)
		}
	}
}

func TestParentAutoClose_EpicsTooOptInClosesPartiallyAddressed(t *testing.T) {
	// epics_too opts in to closing epics, but partially-addressed is still exempt.
	closed, _, _ := runParentSweep(t, func(string) string { return "epics_too" }, nil, stagelabels.PartiallyAddressedLabel)
	if closed {
		t.Fatal("epics_too must NOT close a partially-addressed parent (hivecommons/hive#22998)")
	}
}

func TestParentAutoClose_EpicsTooOptInClosesProposal(t *testing.T) {
	// epics_too opts in to closing epics, but proposal umbrellas are still exempt.
	closed, _, _ := runParentSweep(t, func(string) string { return "epics_too" }, nil, "proposal")
	if closed {
		t.Fatal("epics_too must NOT close a proposal umbrella parent (hivecommons/hive#22998)")
	}
}

func TestParentAutoCloseExempt(t *testing.T) {
	cases := []struct {
		policy string
		labels []string
		exempt bool
	}{
		{"true", nil, false},
		{"true", []string{"Epic"}, true},
		{"true", []string{"hold"}, true},
		{"epics_too", []string{"epic", "hold"}, false},
		{"trackers_too", []string{"epic", "hold"}, false},
		{"false", nil, true},
		// hivecommons/hive#22998: partially-addressed and RFC/proposal umbrellas are never auto-closed.
		{"true", []string{stagelabels.PartiallyAddressedLabel}, true},
		{"true", []string{"proposal"}, true},
		{"true", []string{"kind/proposal"}, true},
		{"true", []string{"rfc"}, true},
		{"true", []string{"kind/design"}, true},
		// hivecommons/hive#22998: partially-addressed and RFC/proposal umbrellas are never
		// auto-closed, even under epics_too/trackers_too.
		{"epics_too", []string{stagelabels.PartiallyAddressedLabel}, true},
		{"epics_too", []string{"proposal"}, true},
		{"trackers_too", []string{"kind/proposal"}, true},
	}
	for _, tc := range cases {
		if got := parentAutoCloseExempt(tc.policy, tc.labels) != ""; got != tc.exempt {
			t.Errorf("policy=%s labels=%v exempt=%v want %v", tc.policy, tc.labels, got, tc.exempt)
		}
	}
}

// spekRFCBody is the body of a Spek-published RFC: the publish marker with
// no `task=` is the umbrella marker, never-claim like `epic`.
const spekRFCBody = "RFC body\n<!-- spek:publish name=n artifact_id=a target=github -->"

// runSpekRFCSweep runs one stage sweep over a Spek-published RFC (#7) whose
// native sub-issues are 3 and 4, under the default parent_autoclose policy.
// states maps each child to "open" or the state_reason it was closed with.
func runSpekRFCSweep(t *testing.T, states map[int]string, children IssueChildren, labels ...string) (closed bool, reason string, res IssueStageResult) {
	t.Helper()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.bodies[7] = spekRFCBody
	for _, n := range []int{3, 4} {
		ref := subIssueRef{Number: n, State: "open"}
		if r := states[n]; r != "open" {
			ref.State = "closed"
			fake.closed[n] = r
		}
		fake.subIssues[7] = append(fake.subIssues[7], ref)
	}
	fake.mu.Unlock()
	rfc := parentInput(&children, append([]string{stagelabels.Actionable.Label()}, labels...)...)
	rfc.Title = "RFC: plan"
	rfc.Body = spekRFCBody
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{rfc})
	res = syncSeeded(t, fake, c, result, store, stageNow())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	reason, closed = fake.closed[7]
	return closed, reason, res
}

// hivecommons/hive#23569: an RFC that is never-claim only through the Spek
// umbrella marker (no `epic` label) stays open while a planned child is open
// and closes as completed with its last child, under the default policy,
// with or without an RFC/proposal label.
func TestParentAutoClose_SpekRFCClosesWithPlannedChildren(t *testing.T) {
	for _, labels := range [][]string{nil, {"proposal"}, {"rfc"}} {
		closed, _, res := runSpekRFCSweep(t,
			map[int]string{3: IssueStateReasonCompleted, 4: "open"},
			IssueChildren{Total: 2, Completed: 1}, labels...)
		if closed || res.ParentsClosed != 0 || res.ParentsAwaitingChildren != 1 {
			t.Fatalf("labels=%v: spek RFC with an open child must stay open: closed=%v res=%+v", labels, closed, res)
		}
		closed, reason, res := runSpekRFCSweep(t,
			map[int]string{3: IssueStateReasonCompleted, 4: IssueStateReasonCompleted},
			IssueChildren{Total: 2, Completed: 2}, labels...)
		if !closed || reason != IssueStateReasonCompleted || res.ParentsClosed != 1 {
			t.Fatalf("labels=%v: spek RFC whose children all completed must close as completed: closed=%v reason=%q res=%+v", labels, closed, reason, res)
		}
	}
}

// A child closed as not planned follows the existing parent policy: it
// counts as closed, so the RFC closes as completed with its last child
// (the same rule TestSyncIssueStageLabels_ParentLedgerFallbackClose pins).
func TestParentAutoClose_SpekRFCChildNotPlannedFollowsPolicy(t *testing.T) {
	closed, reason, res := runSpekRFCSweep(t,
		map[int]string{3: IssueStateReasonCompleted, 4: "not_planned"},
		IssueChildren{Total: 2, Completed: 2})
	if !closed || reason != IssueStateReasonCompleted || res.ParentsClosed != 1 {
		t.Fatalf("spek RFC with a not-planned child: closed=%v reason=%q res=%+v", closed, reason, res)
	}
}

// The Spek marker lifts only the RFC/proposal label exemption: every other
// rule still keeps the RFC open.
func TestParentAutoCloseExempt_SpekUmbrella(t *testing.T) {
	cases := []struct {
		policy string
		labels []string
		exempt bool
	}{
		{"true", nil, false},
		{"true", []string{"proposal"}, false},
		{"true", []string{"kind/proposal"}, false},
		{"true", []string{"rfc"}, false},
		{"true", []string{"kind/design"}, false},
		{"true", []string{"epic"}, true},
		{"true", []string{"hold"}, true},
		{"true", []string{stagelabels.PartiallyAddressedLabel}, true},
		{"epics_too", []string{stagelabels.PartiallyAddressedLabel}, true},
		{"false", nil, true},
	}
	for _, tc := range cases {
		if got := parentAutoCloseExemptFor(tc.policy, tc.labels, true) != ""; got != tc.exempt {
			t.Errorf("policy=%s labels=%v exempt=%v want %v", tc.policy, tc.labels, got, tc.exempt)
		}
	}
}

// runFoldedParentSweep sweeps parent #7 whose native sub-issues #3 and #4
// closed with the given state_reasons, with body and comments on the
// parent, and reports whether it was closed.
func runFoldedParentSweep(t *testing.T, reasons [2]string, body string, comments ...string) (closed bool, res IssueStageResult) {
	t.Helper()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.bodies[7] = body
	fake.commentBodies[7] = append(fake.commentBodies[7], comments...)
	for i, n := range []int{3, 4} {
		fake.subIssues[7] = append(fake.subIssues[7], subIssueRef{Number: n, State: "closed", StateReason: reasons[i]})
	}
	fake.mu.Unlock()
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parentInput(&IssueChildren{Total: 2, Completed: 2}, stagelabels.Actionable.Label())})
	res = syncSeeded(t, fake, c, result, store, stageNow())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, closed = fake.closed[7]
	return closed, res
}

// hivecommons/hive#23727: a consolidated root whose children were all
// closed not planned (folded into it) was closed as completed with "All
// children delivered" before any work existed. It must stay open.
func TestParentAutoClose_ConsolidatedRootFoldedChildrenStaysOpen(t *testing.T) {
	body := "Linux desktop widgets\n" + BundleDirectiveMarker(BundleDirectiveConsolidate)
	closed, res := runFoldedParentSweep(t, [2]string{"not_planned", "not_planned"}, body,
		"Folded into the consolidated root.")
	if closed || res.ParentsClosed != 0 {
		t.Fatalf("consolidated root with folded children must stay open: closed=%v res=%+v", closed, res)
	}
}

// Children closed not planned or duplicate are not delivered work, with or
// without a directive on the parent.
func TestParentAutoClose_NoCompletedChildStaysOpen(t *testing.T) {
	for _, reasons := range [][2]string{{"not_planned", "not_planned"}, {"duplicate", "not_planned"}} {
		closed, res := runFoldedParentSweep(t, reasons, "plain parent")
		if closed || res.ParentsClosed != 0 {
			t.Fatalf("reasons=%v: a parent with no completed child must stay open: closed=%v res=%+v", reasons, closed, res)
		}
	}
}

// A child folded into a consolidated root keeps it open even when a sibling
// completed, and the directive is honored in a comment as well as the body.
func TestParentAutoClose_ConsolidatedRootDirectiveInCommentStaysOpen(t *testing.T) {
	closed, res := runFoldedParentSweep(t, [2]string{IssueStateReasonCompleted, "not_planned"}, "root",
		"Consolidating this family.\n"+BundleDirectiveMarker(BundleDirectiveConsolidate))
	if closed || res.ParentsClosed != 0 {
		t.Fatalf("consolidated root with a folded child must stay open: closed=%v res=%+v", closed, res)
	}
}

// An ordinary umbrella whose children all completed still closes, and so
// does a consolidated root (the decompose-time default stamp) whose
// children were all delivered.
func TestParentAutoClose_AllCompletedChildrenStillClose(t *testing.T) {
	for _, body := range []string{"plain umbrella", "root\n" + BundleDirectiveMarker(BundleDirectiveConsolidate)} {
		closed, res := runFoldedParentSweep(t, [2]string{IssueStateReasonCompleted, IssueStateReasonCompleted}, body)
		if !closed || res.ParentsClosed != 1 {
			t.Fatalf("body=%q: parent whose children all completed must close: closed=%v res=%+v", body, closed, res)
		}
	}
}
