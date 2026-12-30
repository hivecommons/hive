package github

import (
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
)

// --------------------------------------------------------------------------
// clanker_notices.go pure functions
// --------------------------------------------------------------------------

func TestClankerLinkedIssueNumbers_Empty(t *testing.T) {
	got := clankerLinkedIssueNumbers([]int{})
	if got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestClankerLinkedIssueNumbers_Single(t *testing.T) {
	got := clankerLinkedIssueNumbers([]int{12})
	if got != "#12" {
		t.Errorf("got %q, want #12", got)
	}
}

func TestClankerLinkedIssueNumbers_Multiple(t *testing.T) {
	got := clankerLinkedIssueNumbers([]int{12, 34, 56})
	if got != "#12, #34, #56" {
		t.Errorf("got %q, want #12, #34, #56", got)
	}
}

func TestClankerDropPlaceholderLines_RemovesLinesWithPlaceholder(t *testing.T) {
	text := "Line 1\nLine with {placeholder}\nLine 3"
	got := clankerDropPlaceholderLines(text, "{placeholder}")
	if got != "Line 1\nLine 3" {
		t.Errorf("got %q, want 'Line 1\\nLine 3'", got)
	}
}

func TestClankerDropPlaceholderLines_NoPlaceholder(t *testing.T) {
	text := "Line 1\nLine 2\nLine 3"
	got := clankerDropPlaceholderLines(text, "{placeholder}")
	if got != text {
		t.Errorf("got %q, want unchanged", got)
	}
}

func TestClankerDropPlaceholderLines_AllLinesHavePlaceholder(t *testing.T) {
	text := "Line with {placeholder}\nAnother {placeholder}"
	got := clankerDropPlaceholderLines(text, "{placeholder}")
	if got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestRenderClankerNotice_UsesCustomText(t *testing.T) {
	custom := "Custom notice for {linked_issues} and {relay_setup_url}"
	linked := []int{1, 2}
	addendum := "Extra info"
	got := renderClankerNotice("<!-- marker -->", custom, "built-in", linked, addendum)
	if !strings.Contains(got, "Custom notice") {
		t.Errorf("custom text not used: %s", got)
	}
	if !strings.Contains(got, "#1, #2") {
		t.Errorf("linked issues not rendered: %s", got)
	}
	if !strings.Contains(got, "[contributor relay setup]") {
		t.Errorf("relay link not rendered: %s", got)
	}
	if !strings.Contains(got, "Extra info") {
		t.Errorf("addendum not appended: %s", got)
	}
	if !strings.HasPrefix(got, "<!-- marker -->\n") {
		t.Errorf("marker not at start: %s", got)
	}
}

func TestRenderClankerNotice_FallsBackToBuiltIn(t *testing.T) {
	linked := []int{1}
	addendum := "Extra"
	got := renderClankerNotice("<!-- marker -->", "", "built-in text for {linked_issues} and {relay_setup_url}", linked, addendum)
	if !strings.Contains(got, "built-in text") {
		t.Errorf("built-in text not used: %s", got)
	}
	if !strings.Contains(got, "#1") {
		t.Errorf("linked issues not rendered: %s", got)
	}
	if !strings.Contains(got, "Extra") {
		t.Errorf("addendum not appended: %s", got)
	}
}

func TestRenderClankerNotice_NoLinkedIssuesDropsPlaceholderLines(t *testing.T) {
	// Built-in close message has a line with {linked_issues}
	custom := ""
	builtIn := "Line 1\nLinked: {linked_issues}\nLine 3"
	linked := []int{}
	addendum := ""
	got := renderClankerNotice("<!-- marker -->", custom, builtIn, linked, addendum)
	if strings.Contains(got, "{linked_issues}") {
		t.Errorf("placeholder not dropped: %s", got)
	}
	if strings.Contains(got, "Linked:") {
		t.Errorf("line with placeholder not dropped: %s", got)
	}
	if !strings.Contains(got, "Line 1") || !strings.Contains(got, "Line 3") {
		t.Errorf("other lines lost: %s", got)
	}
}

func TestRenderClankerNotice_EmptyAddendum(t *testing.T) {
	got := renderClankerNotice("<!-- marker -->", "custom", "built-in", []int{1}, "")
	if strings.HasSuffix(strings.TrimSpace(got), "\n\n") {
		t.Errorf("trailing newlines from empty addendum: %q", got)
	}
}

func TestClankerNoticeDefaultText_Close(t *testing.T) {
	got := ClankerNoticeDefaultText(config.ClankerActionClose)
	if got != defaultClankerCloseMessage {
		t.Errorf("got %q, want default close message", got)
	}
}

func TestClankerNoticeDefaultText_Park(t *testing.T) {
	got := ClankerNoticeDefaultText(config.ClankerActionPark)
	if got != defaultClankerParkMessage {
		t.Errorf("got %q, want default park message", got)
	}
}

func TestClankerNoticeDefaultText_Report(t *testing.T) {
	got := ClankerNoticeDefaultText(config.ClankerActionReport)
	if got != defaultClankerParkMessage {
		t.Errorf("got %q, want default park message for report", got)
	}
}

func TestClankerNoticeDefaultText_Off(t *testing.T) {
	got := ClankerNoticeDefaultText(config.ClankerActionOff)
	if got != defaultClankerParkMessage {
		t.Errorf("got %q, want default park message for off", got)
	}
}

func TestRenderClankerNoticePreview_Close(t *testing.T) {
	custom := "Custom close for {linked_issues}"
	linked := []int{42}
	addendum := "See docs"
	got := RenderClankerNoticePreview(config.ClankerActionClose, custom, linked, addendum, "")
	if !strings.Contains(got, "Custom close") {
		t.Errorf("custom text not used: %s", got)
	}
	if !strings.Contains(got, "#42") {
		t.Errorf("linked issues not rendered: %s", got)
	}
	if !strings.Contains(got, "See docs") {
		t.Errorf("addendum not appended: %s", got)
	}
	if !strings.Contains(got, ClankerRequestedCloseNoticeMarker) {
		t.Errorf("close marker missing: %s", got)
	}
}

func TestRenderClankerNoticePreview_Park(t *testing.T) {
	custom := "Custom park for {label} and {relay_setup_url}"
	linked := []int{1}
	addendum := "Details"
	got := RenderClankerNoticePreview(config.ClankerActionPark, custom, linked, addendum, "")
	if !strings.Contains(got, "Custom park") {
		t.Errorf("custom text not used: %s", got)
	}
	if !strings.Contains(got, "clanker-requested") {
		t.Errorf("label not rendered: %s", got)
	}
	if !strings.Contains(got, "[contributor relay setup]") {
		t.Errorf("relay link not rendered: %s", got)
	}
	if !strings.Contains(got, "Details") {
		t.Errorf("addendum not appended: %s", got)
	}
	if !strings.Contains(got, ClankerRequestedNoticeMarker) {
		t.Errorf("park marker missing: %s", got)
	}
}

func TestDefaultClankerParkMessagePlaceholder_ReplacesLabel(t *testing.T) {
	got := defaultClankerParkMessagePlaceholder(nil)
	if strings.Contains(got, "{label}") {
		t.Errorf("label placeholder not replaced: %s", got)
	}
	if !strings.Contains(got, config.DefaultClankerRequestedLabel) {
		t.Errorf("default label not inserted: %s", got)
	}
}

func TestClankerCloseNotice_UsesPolicy(t *testing.T) {
	p := config.ClankerPolicy{
		Action:       config.ClankerActionClose,
		CloseMessage: "Policy close for {linked_issues}",
		Addendum:     "Policy addendum",
	}
	linked := []int{7, 8}
	got := clankerCloseNotice(p, linked)
	if !strings.Contains(got, "Policy close") {
		t.Errorf("policy close message not used: %s", got)
	}
	if !strings.Contains(got, "#7, #8") {
		t.Errorf("linked issues not rendered: %s", got)
	}
	if !strings.Contains(got, "Policy addendum") {
		t.Errorf("policy addendum not appended: %s", got)
	}
	if !strings.Contains(got, ClankerRequestedCloseNoticeMarker) {
		t.Errorf("close marker missing: %s", got)
	}
}

func TestClankerCloseNotice_FallsBackToDefault(t *testing.T) {
	p := config.ClankerPolicy{
		Action: config.ClankerActionClose,
	}
	linked := []int{9}
	got := clankerCloseNotice(p, linked)
	// The default close message should be used (check for a distinctive phrase)
	if !strings.Contains(got, "contributor relay") {
		t.Errorf("default close message not used: %s", got)
	}
}

func TestClankerParkNotice_UsesPolicy(t *testing.T) {
	p := config.ClankerPolicy{
		Action:      config.ClankerActionPark,
		ParkMessage: "Policy park for {label}", // Note: {label} placeholder is NOT replaced for custom messages
		Addendum:    "Policy addendum",
		Label:       "custom-label",
	}
	linked := []int{10}
	got := clankerParkNotice(p, linked)
	if !strings.Contains(got, "Policy park") {
		t.Errorf("policy park message not used: %s", got)
	}
	// Custom ParkMessage does NOT have {label} replaced - that's only for default
	if !strings.Contains(got, "{label}") {
		t.Errorf("custom message keeps placeholder: %s", got)
	}
	if !strings.Contains(got, "Policy addendum") {
		t.Errorf("policy addendum not appended: %s", got)
	}
	if !strings.Contains(got, ClankerRequestedNoticeMarker) {
		t.Errorf("park marker missing: %s", got)
	}
}

func TestClankerParkNotice_FallsBackToDefault(t *testing.T) {
	p := config.ClankerPolicy{
		Action: config.ClankerActionPark,
		Label:  "default-label",
	}
	linked := []int{11}
	got := clankerParkNotice(p, linked)
	if !strings.Contains(got, "default-label") {
		t.Errorf("default label not rendered: %s", got)
	}
	if !strings.Contains(got, "contributor relay") {
		t.Errorf("relay link not in default: %s", got)
	}
}

func TestIsClankerRequestedCloseNotice_DetectsMarker(t *testing.T) {
	body := "Some text\n" + ClankerRequestedCloseNoticeMarker + "\nMore text"
	if !IsClankerRequestedCloseNotice(body) {
		t.Error("should detect close notice marker")
	}
}

func TestIsClankerRequestedCloseNotice_NoMarker(t *testing.T) {
	body := "Some text without marker"
	if IsClankerRequestedCloseNotice(body) {
		t.Error("should not detect marker when absent")
	}
}

func TestHasClankerNoticeMarker_FindsMarker(t *testing.T) {
	comments := []*gh.IssueComment{
		{Body: gh.Ptr("No marker here")},
		{Body: gh.Ptr("Has " + ClankerRequestedNoticeMarker + " marker")},
	}
	if !hasClankerNoticeMarker(comments, "", ClankerRequestedNoticeMarker) {
		t.Error("should find marker in comments")
	}
}

func TestHasClankerNoticeMarker_FiltersByBotLogin(t *testing.T) {
	comments := []*gh.IssueComment{
		{Body: gh.Ptr(ClankerRequestedNoticeMarker), User: &gh.User{Login: gh.Ptr("hive-app[bot]")}},
		{Body: gh.Ptr(ClankerRequestedNoticeMarker), User: &gh.User{Login: gh.Ptr("other-bot")}},
	}
	// Should find marker from matching bot
	if !hasClankerNoticeMarker(comments, "hive-app[bot]", ClankerRequestedNoticeMarker) {
		t.Error("should find marker from matching bot")
	}
	// Should find marker from other-bot when filtering for other-bot
	if !hasClankerNoticeMarker(comments, "other-bot", ClankerRequestedNoticeMarker) {
		t.Error("should find marker from other-bot when filtering for other-bot")
	}
	// Should NOT find marker when filtering for a bot that didn't post it
	if hasClankerNoticeMarker(comments, "third-bot", ClankerRequestedNoticeMarker) {
		t.Error("should not find marker when filtering for third-bot")
	}
}

func TestHasClankerNoticeMarker_IgnoresNilComment(t *testing.T) {
	comments := []*gh.IssueComment{
		nil,
		{Body: gh.Ptr(ClankerRequestedNoticeMarker)},
	}
	if !hasClankerNoticeMarker(comments, "", ClankerRequestedNoticeMarker) {
		t.Error("should handle nil comments")
	}
}

func TestHasClankerCloseNotice_Delegates(t *testing.T) {
	comments := []*gh.IssueComment{
		{Body: gh.Ptr(ClankerRequestedCloseNoticeMarker)},
	}
	if !hasClankerCloseNotice(comments, "") {
		t.Error("should delegate to hasClankerNoticeMarker with close marker")
	}
}

const clankerTestContributeURL = "https://hive.example.test/contribute"

const clankerTestContributeLink = "[this hive's contributor page](https://hive.example.test/contribute)"

func TestClankerCloseNotice_DefaultLinksContributePage(t *testing.T) {
	p := config.ClankerPolicy{Action: config.ClankerActionClose, ContributeURL: clankerTestContributeURL}
	got := clankerCloseNotice(p, []int{9})
	want := "Start on " + clankerTestContributeLink + ": sign in with GitHub there and connect your relay."
	if !strings.Contains(got, want) {
		t.Errorf("default close notice lacks the contributor page line %q:\n%s", want, got)
	}
	if strings.Contains(got, "{contribute_url}") {
		t.Errorf("placeholder left unfilled:\n%s", got)
	}
	if strings.Index(got, clankerTestContributeLink) > strings.Index(got, "[contributor relay setup]") {
		t.Errorf("the contributor page link must come before the relay setup link:\n%s", got)
	}
}

func TestClankerCloseNotice_NoPublicOriginDropsContributeLine(t *testing.T) {
	p := config.ClankerPolicy{Action: config.ClankerActionClose}
	got := clankerCloseNotice(p, []int{9})
	if strings.Contains(got, "{contribute_url}") || strings.Contains(got, "Start on") {
		t.Errorf("the contributor page line must be dropped when no public origin is known:\n%s", got)
	}
	if !strings.Contains(got, "[contributor relay setup]") {
		t.Errorf("the rest of the notice must stay:\n%s", got)
	}
}

func TestClankerParkNotice_DefaultLinksContributePage(t *testing.T) {
	p := config.ClankerPolicy{Action: config.ClankerActionPark, Label: "clanker-requested", ContributeURL: clankerTestContributeURL}
	got := clankerParkNotice(p, nil)
	if !strings.Contains(got, "Start on "+clankerTestContributeLink+": sign in with GitHub there and connect your relay.") {
		t.Errorf("default park notice lacks the contributor page line:\n%s", got)
	}
	p.ContributeURL = ""
	got = clankerParkNotice(p, nil)
	if strings.Contains(got, "{contribute_url}") || strings.Contains(got, "Start on") {
		t.Errorf("the contributor page line must be dropped when no public origin is known:\n%s", got)
	}
}

func TestClankerCloseNotice_CustomTextContributePlaceholder(t *testing.T) {
	p := config.ClankerPolicy{Action: config.ClankerActionClose, CloseMessage: "Closed. Join at {contribute_url}.", ContributeURL: clankerTestContributeURL}
	got := clankerCloseNotice(p, nil)
	if !strings.Contains(got, "Closed. Join at "+clankerTestContributeLink+".") {
		t.Errorf("custom text placeholder not filled:\n%s", got)
	}
	p.CloseMessage = "Closed."
	got = clankerCloseNotice(p, nil)
	if strings.Contains(got, "hive.example.test") {
		t.Errorf("a custom text without the placeholder must not gain the link:\n%s", got)
	}
}

func TestFillClankerContributeURL_NoPlaceholderUnchanged(t *testing.T) {
	in := "<!-- marker -->\nNo placeholder here."
	if got := FillClankerContributeURL(in, clankerTestContributeURL); got != in {
		t.Errorf("got %q, want the input unchanged", got)
	}
}

func TestRenderClankerNoticePreview_FillsContributeURL(t *testing.T) {
	got := RenderClankerNoticePreview(config.ClankerActionClose, "", []int{42}, "", clankerTestContributeURL)
	if !strings.Contains(got, clankerTestContributeLink) {
		t.Errorf("preview lacks the contributor page link:\n%s", got)
	}
	got = RenderClankerNoticePreview(config.ClankerActionPark, "", nil, "", clankerTestContributeURL)
	if !strings.Contains(got, clankerTestContributeLink) {
		t.Errorf("park preview lacks the contributor page link:\n%s", got)
	}
}

// TestClankerDefaultNotices_AskForAnIssueFirst pins the built-in wording for
// a PR that links no issue: the issue comes first, then the contributor pool,
// then how to join it.
func TestClankerDefaultNotices_AskForAnIssueFirst(t *testing.T) {
	const first = "Thanks for the pull request. **Please submit the problem or idea as an issue instead.** Once a maintainer accepts the issue, it goes into the queue to be worked on.\n\n" +
		"Pull requests here are created by a shared pool of contributors, who are handed accepted issues to work on through the project's contributor relay. "
	const last = "Want to join the pool? Start on " + clankerTestContributeLink + ": sign in with GitHub there and connect your relay.\n\n" +
		"For full instructions, see [contributor relay setup](" + clankerRelayDocURL + ")."

	wantClose := ClankerRequestedCloseNoticeMarker + "\n" + first +
		"This PR didn't come through the relay, so it has been closed.\n\n" + last
	if got := clankerCloseNotice(config.ClankerPolicy{Action: config.ClankerActionClose, ContributeURL: clankerTestContributeURL}, nil); got != wantClose {
		t.Errorf("close notice:\ngot:\n%s\nwant:\n%s", got, wantClose)
	}

	wantPark := ClankerRequestedNoticeMarker + "\n" + first +
		"This PR didn't come through the relay, so it is parked with the `custom-label` label until it is resubmitted through the relay or a maintainer removes the label.\n\n" + last
	if got := clankerParkNotice(config.ClankerPolicy{Action: config.ClankerActionPark, Label: "custom-label", ContributeURL: clankerTestContributeURL}, nil); got != wantPark {
		t.Errorf("park notice:\ngot:\n%s\nwant:\n%s", got, wantPark)
	}
}

// TestClankerDefaultNotices_LinkedIssuePointsAtThePool pins the built-in
// wording for a PR that links exactly one issue (hivecommons/hive#28580): no
// ask for an issue, the shared pool that works on existing issues instead,
// and no promise that the author is given that issue.
func TestClankerDefaultNotices_LinkedIssuePointsAtThePool(t *testing.T) {
	const first = "Thanks for the pull request. **This PR is for an existing issue (#28159), so there is no need to open a new one.** Work on existing issues goes through a shared pool of contributors: once a maintainer accepts an issue, it is handed to someone in the pool through the project's contributor relay.\n\n"
	const last = "If you'd like to work on issues here, joining the pool is the way to do it. Start on " + clankerTestContributeLink + ": sign in with GitHub there and connect your relay. The hive hands out the issues, so you may not be given this one.\n\n" +
		"For full instructions, see [contributor relay setup](" + clankerRelayDocURL + ")."

	wantClose := ClankerRequestedCloseNoticeMarker + "\n" + first +
		"This PR didn't come through the relay, so it has been closed.\n\n" + last
	if got := clankerCloseNotice(config.ClankerPolicy{Action: config.ClankerActionClose, ContributeURL: clankerTestContributeURL}, []int{28159}); got != wantClose {
		t.Errorf("close notice:\ngot:\n%s\nwant:\n%s", got, wantClose)
	}

	wantPark := ClankerRequestedNoticeMarker + "\n" + first +
		"This PR didn't come through the relay, so it is parked with the `custom-label` label until it is resubmitted through the relay or a maintainer removes the label.\n\n" + last
	if got := clankerParkNotice(config.ClankerPolicy{Action: config.ClankerActionPark, Label: "custom-label", ContributeURL: clankerTestContributeURL}, []int{28159}); got != wantPark {
		t.Errorf("park notice:\ngot:\n%s\nwant:\n%s", got, wantPark)
	}
}

// TestClankerDefaultNotices_LinkedIssuesPlural pins the plural wording for a
// PR that links more than one issue: every issue is named and each sentence
// reads in the plural.
func TestClankerDefaultNotices_LinkedIssuesPlural(t *testing.T) {
	const first = "Thanks for the pull request. **This PR is for existing issues (#12, #34), so there is no need to open new ones.** Work on existing issues goes through a shared pool of contributors: once a maintainer accepts an issue, it is handed to someone in the pool through the project's contributor relay.\n\n"
	const last = "If you'd like to work on issues here, joining the pool is the way to do it. Start on " + clankerTestContributeLink + ": sign in with GitHub there and connect your relay. The hive hands out the issues, so you may not be given them.\n\n" +
		"For full instructions, see [contributor relay setup](" + clankerRelayDocURL + ")."

	wantClose := ClankerRequestedCloseNoticeMarker + "\n" + first +
		"This PR didn't come through the relay, so it has been closed.\n\n" + last
	if got := clankerCloseNotice(config.ClankerPolicy{Action: config.ClankerActionClose, ContributeURL: clankerTestContributeURL}, []int{12, 34}); got != wantClose {
		t.Errorf("close notice:\ngot:\n%s\nwant:\n%s", got, wantClose)
	}

	wantPark := ClankerRequestedNoticeMarker + "\n" + first +
		"This PR didn't come through the relay, so it is parked with the `custom-label` label until it is resubmitted through the relay or a maintainer removes the label.\n\n" + last
	if got := clankerParkNotice(config.ClankerPolicy{Action: config.ClankerActionPark, Label: "custom-label", ContributeURL: clankerTestContributeURL}, []int{12, 34}); got != wantPark {
		t.Errorf("park notice:\ngot:\n%s\nwant:\n%s", got, wantPark)
	}
}

// TestClankerDefaultNotices_LinkedIssueNoPublicOrigin keeps the
// contributor-page drop rule on the linked-issue wording: the line that
// carries the placeholder goes whole, the rest of the notice stays.
func TestClankerDefaultNotices_LinkedIssueNoPublicOrigin(t *testing.T) {
	p := config.ClankerPolicy{Action: config.ClankerActionClose}
	got := clankerCloseNotice(p, []int{9})
	if strings.Contains(got, "{contribute_url}") || strings.Contains(got, "Start on") || strings.Contains(got, "you may not be given this one") {
		t.Errorf("the contributor page line must be dropped when no public origin is known:\n%s", got)
	}
	if !strings.Contains(got, "This PR is for an existing issue (#9)") {
		t.Errorf("the linked-issue opening must stay:\n%s", got)
	}
	if !strings.Contains(got, "[contributor relay setup]") {
		t.Errorf("the relay setup link must stay:\n%s", got)
	}
}

// TestRenderClankerNoticePreview_LinkedCases pins what the dashboard preview
// renders for both cases the built-in wording splits on.
func TestRenderClankerNoticePreview_LinkedCases(t *testing.T) {
	linked := RenderClankerNoticePreview(config.ClankerActionClose, "", []int{123}, "", clankerTestContributeURL)
	if !strings.Contains(linked, "This PR is for an existing issue (#123), so there is no need to open a new one.") {
		t.Errorf("preview with a linked issue lacks the shared-pool wording:\n%s", linked)
	}
	if strings.Contains(linked, "submit the problem or idea as an issue") {
		t.Errorf("preview with a linked issue must not ask for an issue:\n%s", linked)
	}
	unlinked := RenderClankerNoticePreview(config.ClankerActionClose, "", nil, "", clankerTestContributeURL)
	if !strings.Contains(unlinked, "Please submit the problem or idea as an issue instead.") {
		t.Errorf("preview with no linked issue must keep today's wording:\n%s", unlinked)
	}
	park := RenderClankerNoticePreview(config.ClankerActionPark, "", []int{123}, "", clankerTestContributeURL)
	if !strings.Contains(park, "This PR is for an existing issue (#123)") || !strings.Contains(park, "parked with the `"+config.DefaultClankerRequestedLabel+"` label") {
		t.Errorf("park preview with a linked issue must keep its parked sentence:\n%s", park)
	}
}
