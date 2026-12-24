package github

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// writeComment is a comment by a person whose author association GitHub
// reports as assoc (write access for OWNER, MEMBER and COLLABORATOR).
func writeComment(login, assoc, body string) *gh.IssueComment {
	return &gh.IssueComment{
		User:              &gh.User{Login: gh.Ptr(login)},
		Body:              gh.Ptr(body),
		AuthorAssociation: gh.Ptr(assoc),
		HTMLURL:           gh.Ptr("https://example.com/later"),
	}
}

const laterVoiceParkBody = "Recommendation: option C, it is the smallest change.\n\n" +
	"Option A: rewrite the store\nOption B: patch the store\nOption C: document only\n"

// A comment by a person with write access, posted after the text the menu
// read, that recommends a different option must not be silently skipped:
// the notice shows both and says they differ (hivecommons/hive#26502).
func TestUnparkMenuFlagsDifferingLaterWriteRecommendation(t *testing.T) {
	c := menuTestClient()
	review := writeComment("alice", "COLLABORATOR", "Code review: C needs an inbound endpoint the design rules out.\nI recommend option B instead.")
	m := c.unparkMenuFor(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{review})
	if m.laterVoice == nil {
		t.Fatal("a later write-access recommendation must be kept on the menu")
	}
	if m.laterVoice.recommended != "B" || !m.laterVoice.differs {
		t.Fatalf("later voice = %+v, want a differing recommendation of B", m.laterVoice)
	}
	// The menu itself is unchanged: only the hive's own text sets it.
	if m.recommended != "C" || len(m.options) != 3 {
		t.Fatalf("menu = options %v recommended %q, want A,B,C recommending C", m.options, m.recommended)
	}
	notice := renderUnparkNotice(m)
	for _, want := range []string{
		"⚠️ [a later comment](https://example.com/later) by @alice (write access) recommends option B, while the park text recommends option C",
		"They differ; read the comment before replying",
		"`/hive approve` → go with the recommendation (option C)",
	} {
		if !strings.Contains(notice, want) {
			t.Fatalf("notice missing %q:\n%s", want, notice)
		}
	}
}

// The later comment may be newer than a hive comment the options came from:
// only a comment after the newest text the hive read counts.
func TestUnparkMenuLaterVoiceMustFollowTheHivesOwnText(t *testing.T) {
	c := menuTestClient()
	early := writeComment("alice", "MEMBER", "I recommend option A.")
	rePark := ghComment("hive[bot]", "Option A: rewrite\nOption B: patch\nRecommendation: option A.")
	if m := c.unparkMenuFor("no options", menuTestHiveUser, []*gh.IssueComment{early, rePark}); m.laterVoice != nil {
		t.Fatalf("a write-access comment the hive re-parked after must not count, got %+v", m.laterVoice)
	}
	late := writeComment("bob", "OWNER", "On reflection I recommend option B.")
	if m := c.unparkMenuFor("no options", menuTestHiveUser, []*gh.IssueComment{early, rePark, late}); m.laterVoice == nil || !m.laterVoice.differs {
		t.Fatalf("a comment after the newest hive text must count, got %+v", m.laterVoice)
	}
}

// Text from accounts without write access stays untrusted: it never becomes
// a later voice, however much it recommends.
func TestUnparkMenuIgnoresLaterCommentsWithoutWriteAccess(t *testing.T) {
	c := menuTestClient()
	for _, assoc := range []string{"CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "NONE", ""} {
		m := c.unparkMenuFor(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{writeComment("stranger", assoc, "I recommend option A.")})
		if m.laterVoice != nil {
			t.Fatalf("association %q must not become a later voice, got %+v", assoc, m.laterVoice)
		}
	}
}

// A later comment that agrees with the park text, or one that only mentions
// the word "recommend" without naming an option, raises no caution.
func TestUnparkMenuLaterVoiceOnlyFlagsDifferences(t *testing.T) {
	c := menuTestClient()
	agree := writeComment("alice", "COLLABORATOR", "Agreed, I recommend option C too.")
	if m := c.unparkMenuFor(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{agree}); m.laterVoice != nil && m.laterVoice.differs {
		t.Fatalf("an agreeing comment must not be flagged, got %+v", m.laterVoice)
	}
	prose := writeComment("alice", "COLLABORATOR", "The lint action recommends pinning the action.")
	if m := c.unparkMenuFor(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{prose}); m.laterVoice != nil && m.laterVoice.differs {
		t.Fatalf("prose that names no option must not be flagged, got %+v", m.laterVoice)
	}
	// A differing option list is a difference even without a recommendation.
	trimmed := writeComment("alice", "COLLABORATOR", "Option A: rewrite\nOption B: patch")
	m := c.unparkMenuFor(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{trimmed})
	if m.laterVoice == nil || !m.laterVoice.differs {
		t.Fatal("a later comment listing other options must be flagged")
	}
	notice := renderUnparkNotice(m)
	if !strings.Contains(notice, "lists options A, B, while the park text offers A, B, C") {
		t.Fatalf("notice missing the option-list difference:\n%s", notice)
	}
}

// When both texts recommend the same letter but list different options, the
// caution names the option lists, never "recommends option B, while the
// park text recommends option B".
func TestUnparkMenuLaterVoiceSameLetterDifferentOptions(t *testing.T) {
	c := menuTestClient()
	parkBody := "Recommendation: option B, it is the smallest change.\n\n" +
		"Option A: rewrite the store\nOption B: patch the store\nOption C: document only\n"
	later := writeComment("alice", "COLLABORATOR", "Option A: rewrite\nOption B: patch\nI recommend option B; drop C.")
	m := c.unparkMenuFor(parkBody, menuTestHiveUser, []*gh.IssueComment{later})
	if m.laterVoice == nil || !m.laterVoice.differs {
		t.Fatal("a later comment listing other options must be flagged")
	}
	if m.recommended != "B" || m.laterVoice.recommended != "B" {
		t.Fatalf("recommendations = park %q later %q, want B and B", m.recommended, m.laterVoice.recommended)
	}
	notice := renderUnparkNotice(m)
	if !strings.Contains(notice, "lists options A, B, while the park text offers A, B, C") {
		t.Fatalf("notice must name the option-list difference:\n%s", notice)
	}
	if strings.Contains(notice, "recommends option B, while the park text recommends option B") {
		t.Fatalf("notice must not state the same recommendation twice:\n%s", notice)
	}
}

// The "Let hive decide" preview gets the same difference as one line.
func TestIssueDecisionConflictNote(t *testing.T) {
	c := menuTestClient()
	review := writeComment("alice", "COLLABORATOR", "I recommend option B instead.")
	note := c.IssueDecisionConflictNote(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{review})
	if !strings.Contains(note, "a later comment by @alice (write access) recommends option B, while the park text recommends option C") ||
		!strings.Contains(note, "https://example.com/later") {
		t.Fatalf("conflict note = %q, want the difference and the comment URL", note)
	}
	if got := c.IssueDecisionConflictNote(laterVoiceParkBody, menuTestHiveUser, nil); got != "" {
		t.Fatalf("no later comment, got %q", got)
	}
	if got := c.IssueDecisionConflictNote(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{writeComment("alice", "CONTRIBUTOR", "I recommend option B.")}); got != "" {
		t.Fatalf("a comment without write access must not conflict, got %q", got)
	}
}

// The notice the sweep posts carries the caution: a parked issue whose body
// recommends an option a later write-access review disagrees with.
func TestSweepUnparkNoticeCarriesLaterVoiceCaution(t *testing.T) {
	review := humanComment(302, "alice", "Code review: the design rules out the inbound endpoint.\nI recommend option B.")
	review.AuthorAssociation = "COLLABORATOR"
	issue := parkedIssue(32, review)
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	joined := strings.Join(rec.posted[32], "\n")
	if !strings.Contains(joined, unparkNoticeMarker) || !strings.Contains(joined, "recommends option B, while the park text recommends option A") {
		t.Fatalf("notice must carry the later-voice caution, got %v", rec.posted[32])
	}
	if !strings.Contains(joined, "(option A)") {
		t.Fatalf("notice must keep its own options and recommendation, got %v", rec.posted[32])
	}
}

// hivecommons/hive#26502 on a numbered park: the options and the
// recommendation "Let hive decide" reads come from a numbered list, and a
// later write-access review that recommends a different number must be
// flagged just as a lettered one is — the utah#920 shape the
// competing-options rule exists for.
func TestUnparkMenuFlagsDifferingLaterWriteRecommendationOnNumberedPark(t *testing.T) {
	c := menuTestClient()
	body := "Pick one:\n\n1. rewrite the store\n2. patch the store\n3. document only\n\nRecommendation: option 2.\n"
	review := writeComment("alice", "COLLABORATOR", "Code review: 2 keeps the inbound endpoint the design rules out.\nI recommend option 1 instead.")
	m := c.unparkMenuFor(body, menuTestHiveUser, []*gh.IssueComment{review})
	if len(m.options) != 0 {
		t.Fatalf("lettered options = %v, want none on a numbered park", m.options)
	}
	if len(m.numberedOptions) != 3 || m.numberedRecommended != "2" {
		t.Fatalf("numbered park = options %v recommended %q, want 1, 2, 3 recommending 2", m.numberedOptions, m.numberedRecommended)
	}
	if m.laterVoice == nil || !m.laterVoice.differs || m.laterVoice.recommended != "1" {
		t.Fatalf("later voice = %+v, want a differing recommendation of 1", m.laterVoice)
	}
	note := c.IssueDecisionConflictNote(body, menuTestHiveUser, []*gh.IssueComment{review})
	if !strings.Contains(note, "a later comment by @alice (write access) recommends option 1, while the park text recommends option 2") {
		t.Fatalf("conflict note = %q, want the numbered difference", note)
	}
	// The options the delegated decision reads are the same numbered ones,
	// so the refusal and the options it names cannot disagree.
	options, recommended := c.IssueDecisionOptions(body, menuTestHiveUser, []*gh.IssueComment{review})
	if len(options) != 3 || recommended != "2" {
		t.Fatalf("options = %v recommended %q, want the numbered list recommending 2", options, recommended)
	}
	if got := c.IssueDecisionConflictNote(body, menuTestHiveUser, nil); got != "" {
		t.Fatalf("no later comment, got %q", got)
	}
}

// A newer comment that mentions a recommendation but names no option must
// not mask an earlier write-access disagreement: the caution the earlier
// comment earned survives the later prose.
func TestUnparkMenuProseDoesNotMaskAnEarlierDisagreement(t *testing.T) {
	c := menuTestClient()
	disagree := writeComment("alice", "COLLABORATOR", "I recommend option B instead.")
	prose := writeComment("bob", "OWNER", "The lint action recommends pinning the action.")
	m := c.unparkMenuFor(laterVoiceParkBody, menuTestHiveUser, []*gh.IssueComment{disagree, prose})
	if m.laterVoice == nil || !m.laterVoice.differs || m.laterVoice.author != "alice" {
		t.Fatalf("later voice = %+v, want alice's differing recommendation to survive bob's prose", m.laterVoice)
	}
	notice := renderUnparkNotice(m)
	if !strings.Contains(notice, "by @alice (write access) recommends option B, while the park text recommends option C") {
		t.Fatalf("notice must keep the earlier disagreement:\n%s", notice)
	}
}

// A PR the recommended option names that is closed makes the notice say so
// (pluk#656: the notice said to merge alongside a PR that was already
// closed, and so was its replacement).
func TestSweepUnparkNoticeNamesClosedPRInRecommendedOption(t *testing.T) {
	issue := parkedIssue(33)
	issue.Body = "Recommendation: option A.\n\nOption A: merge the roadmap change alongside PR #642\nOption B: document only\n"
	closed := unparkWireIssue{Number: 642, State: "closed", PullRequest: &unparkWirePRLink{URL: "https://example.com/pull/642"}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec.register(closed)
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	joined := strings.Join(rec.posted[33], "\n")
	if !strings.Contains(joined, "the recommended option names PR #642, which is closed") {
		t.Fatalf("notice must name the closed PR, got %v", rec.posted[33])
	}
	// An open PR says nothing.
	issue.Body = "Recommendation: option A.\n\nOption A: merge alongside PR #643\nOption B: document only\n"
	server2, rec2 := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec2.register(unparkWireIssue{Number: 643, State: "open", PullRequest: &unparkWirePRLink{URL: "https://example.com/pull/643"}})
	c2 := newTestClient(t, server2, "org", []string{"repo"})
	c2.SetAppBotLogin("hive[bot]")
	if _, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if joined := strings.Join(rec2.posted[33], "\n"); strings.Contains(joined, "which is closed") {
		t.Fatalf("an open PR must not be named closed, got %v", rec2.posted[33])
	}
	// A merged PR says nothing too: its direction was followed, not gone.
	issue.Body = "Recommendation: option A.\n\nOption A: merge alongside PR #644\nOption B: document only\n"
	server3, rec3 := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec3.register(unparkWireIssue{Number: 644, State: "closed", MergedAt: "2026-12-01T00:00:00Z", PullRequest: &unparkWirePRLink{URL: "https://example.com/pull/644"}})
	c3 := newTestClient(t, server3, "org", []string{"repo"})
	c3.SetAppBotLogin("hive[bot]")
	if _, err := c3.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if joined := strings.Join(rec3.posted[33], "\n"); strings.Contains(joined, "which is closed") {
		t.Fatalf("a merged PR must not be named closed, got %v", rec3.posted[33])
	}
}

// The later comment's recommendation is read from the recommendation
// phrase, not first-token-wins: "A no longer works, so I recommend B"
// recommends B (hivecommons/hive#26502). First-token-wins would read A —
// silently missing the caution when the park recommends A, and naming the
// wrong option when the park recommends B.
func TestUnparkMenuLaterVoiceRecommendationIsPhraseAnchored(t *testing.T) {
	c := menuTestClient()
	review := writeComment("alice", "COLLABORATOR", "A no longer works, so I recommend B.")
	body := "Recommendation: option A.\n\nOption A: rewrite the store\nOption B: patch the store\n"
	m := c.unparkMenuFor(body, menuTestHiveUser, []*gh.IssueComment{review})
	if m.laterVoice == nil || !m.laterVoice.differs || m.laterVoice.recommended != "B" {
		t.Fatalf("later voice = %+v, want a differing recommendation of B", m.laterVoice)
	}
	notice := renderUnparkNotice(m)
	if !strings.Contains(notice, "recommends option B, while the park text recommends option A") {
		t.Fatalf("notice must name B as the later recommendation:\n%s", notice)
	}
	// The same comment on a park that recommends B agrees: no caution.
	agreeing := "Recommendation: option B.\n\nOption A: rewrite the store\nOption B: patch the store\n"
	if m := c.unparkMenuFor(agreeing, menuTestHiveUser, []*gh.IssueComment{review}); m.laterVoice != nil && m.laterVoice.differs {
		t.Fatalf("a comment recommending the park's own option must not be flagged, got %+v", m.laterVoice)
	}
	// Naming the dismissed option by word keeps the phrase anchoring: the
	// option-word letter before "recommend" is the option being dismissed,
	// not the recommendation.
	byWord := writeComment("alice", "COLLABORATOR", "Option A no longer works, so I recommend B.")
	m = c.unparkMenuFor(body, menuTestHiveUser, []*gh.IssueComment{byWord})
	if m.laterVoice == nil || !m.laterVoice.differs || m.laterVoice.recommended != "B" {
		t.Fatalf("later voice = %+v, want a differing recommendation of B", m.laterVoice)
	}
	notice = renderUnparkNotice(m)
	if !strings.Contains(notice, "recommends option B, while the park text recommends option A") {
		t.Fatalf("notice must name B, not the dismissed option A:\n%s", notice)
	}
}

// A write-access comment posted before the hive comment a numbered park's
// options came from was read with the park text, not after it: it must not
// be reported as "a later comment" (hivecommons/hive#26502).
func TestUnparkMenuNumberedParkLaterVoiceMustFollowTheParkComment(t *testing.T) {
	c := menuTestClient()
	park := ghComment("hive[bot]", "Pick one:\n\n1. rewrite the store\n2. patch the store\n")
	early := writeComment("alice", "MEMBER", "I recommend option 2.")
	m := c.unparkMenuFor("no options", menuTestHiveUser, []*gh.IssueComment{early, park})
	if len(m.numberedOptions) != 2 || m.numberedRecommended != "" {
		t.Fatalf("numbered park = options %v recommended %q, want 1, 2 recommending none", m.numberedOptions, m.numberedRecommended)
	}
	if m.laterVoice != nil {
		t.Fatalf("a write-access comment before the numbered park comment must not count, got %+v", m.laterVoice)
	}
	late := writeComment("bob", "OWNER", "On reflection I recommend option 1.")
	m = c.unparkMenuFor("no options", menuTestHiveUser, []*gh.IssueComment{early, park, late})
	if m.laterVoice == nil || !m.laterVoice.differs || m.laterVoice.recommended != "1" {
		t.Fatalf("a comment after the numbered park comment must count, got %+v", m.laterVoice)
	}
}

// The closed-PR caution reaches the notice on a numbered park too
// (hivecommons/hive#26502): the recommended numbered option's summary is
// read, not only the lettered optionText — the utah#920 shape.
func TestSweepUnparkNoticeNamesClosedPRInNumberedPark(t *testing.T) {
	issue := parkedIssue(34)
	issue.Body = "Pick one:\n\n1. document only\n2. merge the roadmap change alongside PR #645\n\nRecommendation: option 2.\n"
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, nil)
	rec.register(unparkWireIssue{Number: 645, State: "closed", PullRequest: &unparkWirePRLink{URL: "https://example.com/pull/645"}})
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	joined := strings.Join(rec.posted[34], "\n")
	if !strings.Contains(joined, "the recommended option names PR #645, which is closed") {
		t.Fatalf("notice must name the closed PR on a numbered park, got %v", rec.posted[34])
	}
}
