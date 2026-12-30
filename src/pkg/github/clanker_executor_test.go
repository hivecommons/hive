package github

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Executor tests for the clanker-requested close and report modes
// (hivecommons/hive#23935), on the same stateful fake-GitHub harness as the
// park tests. The harness here adds the issue edit (close), the reopen
// event and per-PR author IDs and creation times.

// fakeClankerModeEntries is an in-memory ClankerModeEntries: one close-entry
// time, a seen-approved set and a reported set.
type fakeClankerModeEntries struct {
	mu       sync.Mutex
	entered  map[string]map[string]time.Time
	seen     map[string]bool
	reported map[string]bool
}

func newFakeClankerModeEntries() *fakeClankerModeEntries {
	return &fakeClankerModeEntries{entered: map[string]map[string]time.Time{}, seen: map[string]bool{}, reported: map[string]bool{}}
}

// enterClose records a close-mode entry time for repo.
func (f *fakeClankerModeEntries) enterClose(repo string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entered[repo] == nil {
		f.entered[repo] = map[string]time.Time{}
	}
	f.entered[repo][string(config.ClankerActionClose)] = at
}

func (f *fakeClankerModeEntries) enterReport(repo string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entered[repo] == nil {
		f.entered[repo] = map[string]time.Time{}
	}
	f.entered[repo][string(config.ClankerActionReport)] = at
}

func (f *fakeClankerModeEntries) EnteredAt(repo string, action config.ClankerAction) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at, ok := f.entered[repo][string(action)]
	return at, ok
}

func (f *fakeClankerModeEntries) MarkSeenApproved(repo string, number int, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[repo+"#"+strconv.Itoa(number)] = true
}

func (f *fakeClankerModeEntries) SeenApproved(repo string, number int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[repo+"#"+strconv.Itoa(number)]
}

func (f *fakeClankerModeEntries) MarkReportedWouldClose(repo string, number int, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reported[repo+"#"+strconv.Itoa(number)] = true
}

func (f *fakeClankerModeEntries) ReportedWouldClose(repo string, number int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reported[repo+"#"+strconv.Itoa(number)]
}

func (f *fakeClankerModeEntries) PrunePR(repo string, number int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.seen, repo+"#"+strconv.Itoa(number))
	delete(f.reported, repo+"#"+strconv.Itoa(number))
}

// clankerCloseTestClient wires a client with the full #23935 predicate set:
// a fixed policy, an approval predicate and mode entries.
func clankerCloseTestClient(t *testing.T, h *clankerPRHarness, policy config.ClankerPolicy, approval ClankerApprovalFunc, entries ClankerModeEntries) *Client {
	t.Helper()
	c, _ := clankerTestClient(t, h, clankerFilter(true))
	c.SetClankerPolicy(func(string) config.ClankerPolicy { return policy })
	if approval != nil {
		c.SetClankerApproval(approval)
	}
	if entries != nil {
		c.SetClankerModeEntries(entries)
	}
	return c
}

func clankerUnapproved() ClankerApprovalFunc {
	return func(string, string, int64, string) (ClankerApproval, error) {
		return ClankerApproval{Reasons: []ClankerReason{ClankerReasonNoAssociation, ClankerReasonNotOnAccountList}}, nil
	}
}

func clankerApprovedBy() ClankerApprovalFunc {
	return func(string, string, int64, string) (ClankerApproval, error) {
		return ClankerApproval{Approved: true}, nil
	}
}

// clankerCloseScenario builds the common close-mode setup: the repository
// entered close an hour ago, and the PR was opened five minutes ago.
func clankerCloseScenario(t *testing.T, pr clankerTestPR, more ...clankerTestPR) (*clankerPRHarness, *Client, *fakeClankerModeEntries) {
	t.Helper()
	h := newClankerPRHarness(t, append([]clankerTestPR{pr}, more...)...)
	entries := newFakeClankerModeEntries()
	entries.enterClose("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, closePolicy(), clankerUnapproved(), entries)
	return h, c, entries
}

func clankerStrangerPR(number int) clankerTestPR {
	return clankerTestPR{number: number, login: "stranger", userType: "User", association: "NONE", userID: 42, createdHoursAgo: 0.1}
}

// TestClanker_ClosesUnapprovedAfterEntry is the close-mode acceptance path:
// an unapproved author's PR opened after entry is labelled, given exactly
// one close notice, and closed.
func TestClanker_ClosesUnapprovedAfterEntry(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(7))
	recs := captureAudit(c)

	got := c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(7)), nil, nil)
	if !h.hasLabel(7, "clanker-requested") {
		t.Fatal("close must apply the policy label")
	}
	if len(got) != 1 || got[0] != "clanker-requested" {
		t.Fatalf("labels = %v, want the policy label", got)
	}
	if !h.isClosed(7) {
		t.Fatal("PR not closed")
	}
	if n := h.commentCount(7); n != 1 {
		t.Fatalf("comments = %d, want exactly one close notice", n)
	}
	body := h.comments[7][0].body
	if !strings.Contains(body, ClankerRequestedCloseNoticeMarker) {
		t.Errorf("notice missing the close marker:\n%s", body)
	}
	if strings.Contains(body, ClankerRequestedNoticeMarker+"\n") && !strings.Contains(body, ClankerRequestedCloseNoticeMarker) {
		t.Errorf("close notice must not reuse the park marker")
	}
	rec, ok := findAudit(*recs, AuditActionClankerRequestedClosed)
	if !ok {
		t.Fatalf("missing close audit: %#v", *recs)
	}
	for _, want := range []string{"author_login=stranger", "author_id=42", "reasons=no_association,not_on_account_list", "actor=governor"} {
		if !strings.Contains(rec.Detail, want) {
			t.Errorf("close audit missing %q: %s", want, rec.Detail)
		}
	}
}

// TestClanker_ParksBeforeEntry: a PR already open when the repository
// entered close gets today's park treatment, not a close.
func TestClanker_ParksBeforeEntry(t *testing.T) {
	pr := clankerStrangerPR(8)
	pr.createdHoursAgo = 3 // open well before the entry an hour ago
	h, c, _ := clankerCloseScenario(t, pr)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if h.isClosed(8) {
		t.Fatal("pre-entry PR must not be closed")
	}
	if !h.hasLabel(8, "clanker-requested") {
		t.Fatal("pre-entry PR must be parked")
	}
	if n := h.commentCount(8); n != 1 || !strings.Contains(h.comments[8][0].body, ClankerRequestedNoticeMarker) {
		t.Fatalf("pre-entry PR must get the park notice, comments = %d", n)
	}
}

// TestClanker_ReportWritesAuditOnly: report mode changes nothing on GitHub
// and records one "would close" entry with the reasons.
func TestClanker_ReportWritesAuditOnly(t *testing.T) {
	h := newClankerPRHarness(t, clankerStrangerPR(9))
	entries := newFakeClankerModeEntries()
	entries.enterReport("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, reportPolicy(), clankerUnapproved(), entries)
	recs := captureAudit(c)

	for i := 0; i < 2; i++ {
		c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(9)), nil, nil)
	}
	if h.isClosed(9) || h.hasLabel(9, "clanker-requested") || h.commentCount(9) != 0 {
		t.Fatalf("report mode changed GitHub: closed=%v label=%v comments=%d",
			h.isClosed(9), h.hasLabel(9, "clanker-requested"), h.commentCount(9))
	}
	rec, ok := findAudit(*recs, AuditActionClankerRequestedWouldClose)
	if !ok {
		t.Fatalf("missing would-close audit: %#v", *recs)
	}
	if !strings.Contains(rec.Detail, "reasons=no_association,not_on_account_list") {
		t.Errorf("would-close audit missing reasons: %s", rec.Detail)
	}
	var count int
	for _, r := range *recs {
		if r.Action == AuditActionClankerRequestedWouldClose {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("would-close entries = %d, want exactly one across evaluations", count)
	}
}

// TestClanker_RecloseWithoutSecondNotice: the author reopens their
// policy-closed PR and it is closed again, silently.
func TestClanker_RecloseWithoutSecondNotice(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(10))
	pr := clankerStrangerPR(10)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if !h.isClosed(10) {
		t.Fatal("setup: PR not closed")
	}
	h.reopen(10, "stranger")
	recs := captureAudit(c)

	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), h.labelsOf(10), nil)
	if !h.isClosed(10) {
		t.Fatal("author reopen must be closed again")
	}
	if n := h.commentCount(10); n != 1 {
		t.Fatalf("comments = %d, want no second close notice", n)
	}
	if _, ok := findAudit(*recs, AuditActionClankerRequestedReclosed); !ok {
		t.Fatalf("missing re-close audit: %#v", *recs)
	}
}

// TestClanker_MaintainerReopenIsRelease: a person reopening a policy-closed
// PR releases it: the hive removes its own label and never acts again.
func TestClanker_MaintainerReopenIsRelease(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(11))
	pr := clankerStrangerPR(11)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	h.reopen(11, "maintainer")
	recs := captureAudit(c)

	for i := 0; i < 2; i++ {
		c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), h.labelsOf(11), nil)
	}
	if h.isClosed(11) {
		t.Fatal("released PR must stay open")
	}
	if h.hasLabel(11, "clanker-requested") {
		t.Fatal("release cleanup must remove the policy label")
	}
	if n := h.commentCount(11); n != 1 {
		t.Fatalf("comments = %d, want no further notice", n)
	}
	if _, ok := findAudit(*recs, AuditActionClankerRequestedReleased); !ok {
		t.Fatalf("missing release audit: %#v", *recs)
	}
}

// TestClanker_ApprovedAuthorReopenCleansLabel: an author whose PR the
// policy closed, approved since, reopens it: the label goes, review
// proceeds.
func TestClanker_ApprovedAuthorReopenCleansLabel(t *testing.T) {
	h := newClankerPRHarness(t, clankerStrangerPR(12))
	entries := newFakeClankerModeEntries()
	entries.enterClose("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, closePolicy(), clankerUnapproved(), entries)
	pr := clankerStrangerPR(12)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if !h.isClosed(12) {
		t.Fatal("setup: PR not closed")
	}
	h.reopen(12, "stranger")
	c.SetClankerApproval(clankerApprovedBy())

	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), h.labelsOf(12), nil)
	if h.isClosed(12) || h.hasLabel(12, "clanker-requested") {
		t.Fatalf("approved reopen must stay open and unlabelled: closed=%v label=%v",
			h.isClosed(12), h.hasLabel(12, "clanker-requested"))
	}
	if !entries.SeenApproved("o/r", 12) {
		t.Error("approved evaluation must be recorded as seen-approved")
	}
}

// TestClanker_LostApprovalParksNotCloses: an open PR whose author was
// approved when it was evaluated, and is not now, is parked, never closed.
func TestClanker_LostApprovalParksNotCloses(t *testing.T) {
	h, c, entries := clankerCloseScenario(t, clankerStrangerPR(13))
	pr := clankerStrangerPR(13)
	// The author was approved while the PR was open.
	entries.MarkSeenApproved("o/r", 13, time.Now().Add(-30*time.Minute))
	c.SetClankerApproval(clankerUnapproved())

	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if h.isClosed(13) {
		t.Fatal("losing approval must never close an open PR")
	}
	if !h.hasLabel(13, "clanker-requested") {
		t.Fatal("losing approval in a close repository must park")
	}
}

// TestClanker_SafetyLimitParks61st: beyond 60 automatic closes in an hour,
// the next PR is parked with the park notice and the deferral is audited.
func TestClanker_SafetyLimitParks61st(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(14))
	var seeds []time.Time
	for i := 0; i < ClankerRequestedHourlyCloseLimit; i++ {
		seeds = append(seeds, time.Now().Add(-time.Minute))
	}
	c.SeedClankerRequestedCloses("o/r", seeds)
	recs := captureAudit(c)

	pr := clankerStrangerPR(14)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if h.isClosed(14) {
		t.Fatal("the 61st close must be deferred")
	}
	if !h.hasLabel(14, "clanker-requested") || h.commentCount(14) != 1 {
		t.Fatalf("the 61st PR must be parked with the park notice: label=%v comments=%d",
			h.hasLabel(14, "clanker-requested"), h.commentCount(14))
	}
	if !strings.Contains(h.comments[14][0].body, ClankerRequestedNoticeMarker) {
		t.Error("the deferred PR must get the park notice, not the close notice")
	}
	if _, ok := findAudit(*recs, AuditActionClankerRequestedSafetyDeferred); !ok {
		t.Fatalf("missing safety-deferral audit: %#v", *recs)
	}
}

// TestClanker_RecloseBypassesSafetyLimit: an author's reopen is re-closed
// even after 60 automatic closes in the hour.
func TestClanker_RecloseBypassesSafetyLimit(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(15))
	var seeds []time.Time
	for i := 0; i < ClankerRequestedHourlyCloseLimit; i++ {
		seeds = append(seeds, time.Now().Add(-time.Minute))
	}
	c.SeedClankerRequestedCloses("o/r", seeds)
	pr := clankerStrangerPR(15)
	// The policy closed this PR earlier (label and close notice), and the
	// author reopened it; the hour is already at its limit.
	h.reopen(15, "stranger")
	h.comments[15] = append(h.comments[15], clankerTestComment{login: clankerTestAppBot, body: clankerCloseNotice(closePolicy(), nil)})
	h.labels[15]["clanker-requested"] = true

	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), h.labelsOf(15), nil)
	if !h.isClosed(15) {
		t.Fatal("a re-close must bypass the hourly limit")
	}
	if n := h.commentCount(15); n != 1 {
		t.Fatalf("comments = %d, want no second notice", n)
	}
}

// TestClanker_ApprovalCheckErrorDefers: when the approval check cannot be
// completed, nothing happens.
func TestClanker_ApprovalCheckErrorDefers(t *testing.T) {
	h := newClankerPRHarness(t, clankerStrangerPR(16))
	entries := newFakeClankerModeEntries()
	entries.enterClose("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, closePolicy(), func(string, string, int64, string) (ClankerApproval, error) {
		return ClankerApproval{}, errors.New("registry down")
	}, entries)
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(16)), nil, nil)
	if h.isClosed(16) || h.hasLabel(16, "clanker-requested") || h.commentCount(16) != 0 || len(h.calls) != 0 {
		t.Fatalf("a failed check must take no action: closed=%v label=%v comments=%d calls=%v",
			h.isClosed(16), h.hasLabel(16, "clanker-requested"), h.commentCount(16), h.calls)
	}
}

// TestClanker_CloseNoticeFailureLeavesPROpen: nothing is closed without its
// notice; a failed notice rolls the label back.
func TestClanker_CloseNoticeFailureLeavesPROpen(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(17))
	h.fail["post-comment"] = true
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(17)), nil, nil)
	if h.isClosed(17) {
		t.Fatal("a PR whose notice failed must not be closed")
	}
	if h.hasLabel(17, "clanker-requested") {
		t.Fatal("the label must be rolled back with the failed notice")
	}
}

// TestClanker_RelayLedgerSurvivesClaimExpiry: a PR recorded by the relay
// ledger is never parked or closed once the live claim has expired.
func TestClanker_RelayLedgerSurvivesClaimExpiry(t *testing.T) {
	pr := clankerStrangerPR(18)
	h := newClankerPRHarness(t, pr)
	entries := newFakeClankerModeEntries()
	entries.enterClose("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, closePolicy(), clankerUnapproved(), entries)
	// No live claim (SetRelayContributor never called), but the durable
	// ledger predicate knows the PR.
	c.SetRelayPR(func(repo string, number int, login string) bool { return number == 18 })
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if h.isClosed(18) || h.hasLabel(18, "clanker-requested") || h.commentCount(18) != 0 || len(h.calls) != 0 {
		t.Fatalf("a relay PR must be untouched: closed=%v label=%v comments=%d calls=%v",
			h.isClosed(18), h.hasLabel(18, "clanker-requested"), h.commentCount(18), h.calls)
	}
}

// TestClanker_LiveClaimStillAnswers: the live claim keeps working when only
// the old-style predicate is installed.
func TestClanker_LiveClaimStillAnswers(t *testing.T) {
	pr := clankerStrangerPR(19)
	h := newClankerPRHarness(t, pr)
	entries := newFakeClankerModeEntries()
	entries.enterClose("o/r", time.Now().Add(-time.Hour))
	c := clankerCloseTestClient(t, h, closePolicy(), clankerUnapproved(), entries)
	c.SetRelayContributor(func(login string) bool { return login == "stranger" })
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if len(h.calls) != 0 {
		t.Fatalf("a live-claim relay PR must be untouched, calls = %v", h.calls)
	}
}

// TestClanker_EditedNoticesAndLinkedIssues: the custom close notice is
// used, its placeholders render, the linked issues are named, and the
// addendum follows the notice text.
func TestClanker_EditedNoticesAndLinkedIssues(t *testing.T) {
	pr := clankerStrangerPR(20)
	pr.body = "Fixes #12 and fixes #34."
	h, c, _ := clankerCloseScenario(t, pr)
	policy := closePolicy()
	policy.CloseMessage = "Custom close text for {linked_issues}, see {relay_setup_url}."
	policy.Addendum = "See CONTRIBUTING.md."
	c.SetClankerPolicy(func(string) config.ClankerPolicy { return policy })

	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if !h.isClosed(20) {
		t.Fatal("setup: PR not closed")
	}
	body := h.comments[20][0].body
	for _, want := range []string{
		ClankerRequestedCloseNoticeMarker,
		"Custom close text for #12, #34, see [contributor relay setup](" + clankerRelayDocURL + ").",
		"See CONTRIBUTING.md.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("notice missing %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "See CONTRIBUTING.md.") < strings.Index(body, "Custom close text") {
		t.Errorf("the addendum must follow the notice text:\n%s", body)
	}
}

// TestClanker_DefaultCloseNoticeForLinkedIssue: a PR that links an issue gets
// the built-in close notice that points at the shared pool working on
// existing issues, not the wording that asks for an issue
// (hivecommons/hive#28580).
func TestClanker_DefaultCloseNoticeForLinkedIssue(t *testing.T) {
	pr := clankerStrangerPR(22)
	pr.body = "Fixes #12."
	h, c, _ := clankerCloseScenario(t, pr)

	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), nil, nil)
	if !h.isClosed(22) {
		t.Fatal("setup: PR not closed")
	}
	body := h.comments[22][0].body
	for _, want := range []string{
		ClankerRequestedCloseNoticeMarker,
		"**This PR is for an existing issue (#12), so there is no need to open a new one.**",
		"This PR didn't come through the relay, so it has been closed.",
		"[contributor relay setup](" + clankerRelayDocURL + ")",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("notice missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "submit the problem or idea as an issue") {
		t.Errorf("a PR that links an issue must not be asked for one:\n%s", body)
	}
}

// TestClanker_NoticeWithoutLinkedIssues: a PR that links no issue leaves
// out the linked-issue text entirely.
func TestClanker_NoticeWithoutLinkedIssues(t *testing.T) {
	const text = "Closed.\n\nIt is linked to {linked_issues}."
	body := renderClankerNotice(ClankerRequestedCloseNoticeMarker, "", text, nil, "")
	if strings.Contains(body, "linked to") {
		t.Errorf("notice with no linked issues must drop the linked-issue line:\n%s", body)
	}
	one := renderClankerNotice(ClankerRequestedCloseNoticeMarker, "", text, []int{12}, "")
	if !strings.Contains(one, "#12") {
		t.Errorf("notice must name the linked issue:\n%s", one)
	}
	two := renderClankerNotice(ClankerRequestedCloseNoticeMarker, "", text, []int{12, 34}, "")
	if !strings.Contains(two, "#12, #34") {
		t.Errorf("notice must name both linked issues:\n%s", two)
	}
}

// TestClanker_RelaysLinkTargetsCurrentLine pins the relay setup link to
// this release line's documentation.
func TestClanker_RelaysLinkTargetsCurrentLine(t *testing.T) {
	if !strings.Contains(clankerRelayDocURL, "/blob/v6/") {
		t.Fatalf("relay doc link %q must target the current release line", clankerRelayDocURL)
	}
}

// TestClanker_ParkedStaysParkedInCloseMode: a PR the policy parked (before
// entry, or by the safety limit) is not closed by later evaluations.
func TestClanker_ParkedStaysParkedInCloseMode(t *testing.T) {
	pr := clankerStrangerPR(21)
	pr.createdHoursAgo = 3
	h, c, _ := clankerCloseScenario(t, pr)
	for i := 0; i < 2; i++ {
		c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(pr), h.labelsOf(21), nil)
	}
	if h.isClosed(21) {
		t.Fatal("a parked PR must not be closed by later evaluations")
	}
	if n := h.commentCount(21); n != 1 {
		t.Fatalf("comments = %d, want the single park notice", n)
	}
}

// TestClanker_ClosesThroughDefaultWritebackGate: with a real gate at its
// defaults, close mode labels, notices and closes the PR.
func TestClanker_ClosesThroughDefaultWritebackGate(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(31))
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return 6 }}, ""))
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(31)), nil, nil)
	if !h.isClosed(31) {
		t.Fatal("default gate must allow the clanker-requested close")
	}
	if n := h.commentCount(31); n != 1 {
		t.Fatalf("comments = %d, want exactly one close notice", n)
	}
}

// TestClanker_RefusedCloseWritesNothing: when the gate refuses the close, no
// label and no "has been closed" notice are left on an open PR.
func TestClanker_RefusedCloseWritesNothing(t *testing.T) {
	h, c, _ := clankerCloseScenario(t, clankerStrangerPR(32))
	c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{"o/r": {Mode: writeback.RepoModeOff}}}, writeback.Deps{LevelFor: func(string) int { return 6 }}, ""))
	c.evaluateClankerRequestedPR(t.Context(), "r", ghPR(clankerStrangerPR(32)), nil, nil)
	if h.isClosed(32) {
		t.Fatal("a refused close must leave the PR open")
	}
	if n := h.commentCount(32); n != 0 {
		t.Fatalf("comments = %d, want none when the close is refused", n)
	}
	if h.hasLabel(32, "clanker-requested") {
		t.Fatal("a refused close must not label the PR")
	}
}
