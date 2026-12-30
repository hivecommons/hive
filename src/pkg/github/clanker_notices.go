package github

import (
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

// Editable close and park notices for the clanker-requested policy
// (hivecommons/hive#23935). The operator's text (hive-wide, or a repository
// override) is rendered with three placeholders: {linked_issues},
// {relay_setup_url} and {contribute_url}. The hive's own marker is always prepended outside the
// operator's text, so editing the wording can never break the "one notice of
// each kind per PR" guard. The existing addendum is appended after both.
// The built-in wording splits on whether the PR links an issue
// (hivecommons/hive#28580): a PR that links one is pointed at the shared pool
// that works on existing issues, while a PR that links none is asked for an
// issue.

// clankerLinkedIssuesPlaceholder renders the PR's linked issue numbers, or
// nothing.
const clankerLinkedIssuesPlaceholder = "{linked_issues}"

// clankerRelaySetupURLPlaceholder renders a link to the contributor relay
// setup documentation for this release line.
const clankerRelaySetupURLPlaceholder = "{relay_setup_url}"

// clankerContributeURLPlaceholder renders a link to this hive's contributor
// page. A line that carries it is dropped whole when the hive knows no
// public origin.
const clankerContributeURLPlaceholder = "{contribute_url}"

// clankerContributeLinkText is the link text for the contributor page.
const clankerContributeLinkText = "this hive's contributor page"

// clankerNoticeIssueFirst opens both built-in notices for a PR that links no
// issue: an issue is what the project wants from an author who is not in the
// contributor pool.
const clankerNoticeIssueFirst = "Thanks for the pull request. **Please submit the problem or idea as an issue instead.** Once a maintainer accepts the issue, it goes into the queue to be worked on.\n\n" +
	"Pull requests here are created by a shared pool of contributors, who are handed accepted issues to work on through the project's contributor relay. "

// clankerNoticeJoinPool closes both built-in notices for a PR that links no
// issue. The contributor page sentence sits on its own line so it can be
// dropped whole when the hive knows no public origin.
const clankerNoticeJoinPool = "Want to join the pool? Start on {contribute_url}: sign in with GitHub there and connect your relay.\n\n" +
	"For full instructions, see {relay_setup_url}."

// clankerNoticeLinkedIssueFirst opens both built-in notices for a PR that
// links exactly one issue (hivecommons/hive#28580): the author has nothing to
// submit, so the notice points at the shared pool that works on existing
// issues instead of asking for an issue.
const clankerNoticeLinkedIssueFirst = "Thanks for the pull request. **This PR is for an existing issue ({linked_issues}), so there is no need to open a new one.** Work on existing issues goes through a shared pool of contributors: once a maintainer accepts an issue, it is handed to someone in the pool through the project's contributor relay.\n\n"

// clankerNoticeLinkedIssuesFirst is the same opening for a PR that links more
// than one issue.
const clankerNoticeLinkedIssuesFirst = "Thanks for the pull request. **This PR is for existing issues ({linked_issues}), so there is no need to open new ones.** Work on existing issues goes through a shared pool of contributors: once a maintainer accepts an issue, it is handed to someone in the pool through the project's contributor relay.\n\n"

// clankerNoticeJoinPoolLinkedIssue closes both built-in notices for a PR that
// links exactly one issue. The contributor page sentence sits on its own line
// so it can be dropped whole when the hive knows no public origin.
const clankerNoticeJoinPoolLinkedIssue = "If you'd like to work on issues here, joining the pool is the way to do it. Start on {contribute_url}: sign in with GitHub there and connect your relay. The hive hands out the issues, so you may not be given this one.\n\n" +
	"For full instructions, see {relay_setup_url}."

// clankerNoticeJoinPoolLinkedIssues is the same closing for a PR that links
// more than one issue.
const clankerNoticeJoinPoolLinkedIssues = "If you'd like to work on issues here, joining the pool is the way to do it. Start on {contribute_url}: sign in with GitHub there and connect your relay. The hive hands out the issues, so you may not be given them.\n\n" +
	"For full instructions, see {relay_setup_url}."

// defaultClankerCloseMessage is the built-in close notice wording for a PR
// that links no issue.
const defaultClankerCloseMessage = clankerNoticeIssueFirst +
	"This PR didn't come through the relay, so it has been closed.\n\n" +
	clankerNoticeJoinPool

// defaultClankerParkMessage is the built-in park notice wording for a PR
// that links no issue.
const defaultClankerParkMessage = clankerNoticeIssueFirst +
	"This PR didn't come through the relay, so it is parked with the `{label}` label until it is resubmitted through the relay or a maintainer removes the label.\n\n" +
	clankerNoticeJoinPool

// clankerLinkedIssueFirst returns the opening of both built-in notices for a
// PR that links existing issues, pluralised when it links more than one.
func clankerLinkedIssueFirst(linked []int) string {
	if len(linked) == 1 {
		return clankerNoticeLinkedIssueFirst
	}
	return clankerNoticeLinkedIssuesFirst
}

// clankerLinkedIssueJoinPool returns the closing of both built-in notices for
// a PR that links existing issues, pluralised when it links more than one.
func clankerLinkedIssueJoinPool(linked []int) string {
	if len(linked) == 1 {
		return clankerNoticeJoinPoolLinkedIssue
	}
	return clankerNoticeJoinPoolLinkedIssues
}

// defaultClankerCloseMessageFor returns the built-in close notice wording for
// the PR's linked issues: the shared-pool wording of hivecommons/hive#28580
// when it links at least one, and the wording that asks for an issue when it
// links none.
func defaultClankerCloseMessageFor(linked []int) string {
	if len(linked) == 0 {
		return defaultClankerCloseMessage
	}
	return clankerLinkedIssueFirst(linked) +
		"This PR didn't come through the relay, so it has been closed.\n\n" +
		clankerLinkedIssueJoinPool(linked)
}

// defaultClankerParkMessageFor returns the built-in park notice wording for
// the PR's linked issues, on the same split as the close wording.
func defaultClankerParkMessageFor(linked []int) string {
	if len(linked) == 0 {
		return defaultClankerParkMessage
	}
	return clankerLinkedIssueFirst(linked) +
		"This PR didn't come through the relay, so it is parked with the `{label}` label until it is resubmitted through the relay or a maintainer removes the label.\n\n" +
		clankerLinkedIssueJoinPool(linked)
}

// clankerRelaySetupLink renders the relay setup placeholder as a markdown
// link.
const clankerRelaySetupLink = "[contributor relay setup](" + clankerRelayDocURL + ")"

// IsClankerRequestedCloseNotice reports whether a PR comment is the close
// notice.
func IsClankerRequestedCloseNotice(body string) bool {
	return strings.Contains(body, ClankerRequestedCloseNoticeMarker)
}

func hasClankerNoticeMarker(comments []*gh.IssueComment, appBotLogin, marker string) bool {
	for _, comment := range comments {
		if comment == nil {
			continue
		}
		if strings.TrimSpace(appBotLogin) != "" && !strings.EqualFold(safeGetLogin(comment.GetUser()), appBotLogin) {
			continue
		}
		if strings.Contains(comment.GetBody(), marker) {
			return true
		}
	}
	return false
}

func hasClankerCloseNotice(comments []*gh.IssueComment, appBotLogin string) bool {
	return hasClankerNoticeMarker(comments, appBotLogin, ClankerRequestedCloseNoticeMarker)
}

// clankerLinkedIssueNumbers renders the linked-issue placeholder value: the
// issue numbers as "#1, #2", or "" when there are none.
func clankerLinkedIssueNumbers(numbers []int) string {
	if len(numbers) == 0 {
		return ""
	}
	parts := make([]string, 0, len(numbers))
	for _, n := range numbers {
		parts = append(parts, "#"+strconv.Itoa(n))
	}
	return strings.Join(parts, ", ")
}

// clankerDropPlaceholderLines drops every line that still contains an
// unfilled placeholder, so a notice with no linked issues leaves out the
// text that refers to them instead of rendering an empty list.
func clankerDropPlaceholderLines(text, placeholder string) string {
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if strings.Contains(line, placeholder) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// FillClankerContributeURL fills the {contribute_url} placeholder in a
// rendered notice with a markdown link to contributeURL. When contributeURL
// is empty, every line that carries the placeholder is dropped. A text
// without the placeholder is returned unchanged.
func FillClankerContributeURL(text, contributeURL string) string {
	if !strings.Contains(text, clankerContributeURLPlaceholder) {
		return text
	}
	u := strings.TrimSpace(contributeURL)
	if u == "" {
		return clankerDropPlaceholderLines(text, clankerContributeURLPlaceholder)
	}
	return strings.ReplaceAll(text, clankerContributeURLPlaceholder, "["+clankerContributeLinkText+"]("+u+")")
}

// renderClankerNotice renders one notice kind from the operator's custom
// text (or the built-in wording), the linked issue numbers and the addendum.
// The marker is always the first line, outside the editable text.
func renderClankerNotice(marker, custom, builtIn string, linked []int, addendum string) string {
	text := strings.TrimSpace(custom)
	if text == "" {
		text = builtIn
	}
	text = strings.ReplaceAll(text, clankerRelaySetupURLPlaceholder, clankerRelaySetupLink)
	if len(linked) == 0 {
		text = clankerDropPlaceholderLines(text, clankerLinkedIssuesPlaceholder)
	} else {
		text = strings.ReplaceAll(text, clankerLinkedIssuesPlaceholder, clankerLinkedIssueNumbers(linked))
	}
	if a := strings.TrimSpace(addendum); a != "" {
		text += "\n\n" + a
	}
	return marker + "\n" + strings.TrimSpace(text)
}

// ClankerNoticeDefaultText returns the built-in notice template for kind,
// with its placeholders unfilled, for the dashboard's notice editor and its
// reset control: the wording a PR that links no issue receives. The wording
// for a PR that links one is chosen at render time (see
// defaultClankerCloseMessageFor). Both templates carry {contribute_url} and
// {relay_setup_url}; the park template also carries {label}.
func ClankerNoticeDefaultText(kind config.ClankerAction) string {
	if kind == config.ClankerActionClose {
		return defaultClankerCloseMessage
	}
	return defaultClankerParkMessage
}

// RenderClankerNoticePreview renders a notice exactly as it would be posted,
// for the dashboard's preview control. It posts nothing. linked is the
// example linked issue or issues the preview is rendered for, so the built-in
// wording matches what a PR with those links would receive. contributeURL is
// this hive's contributor page, or "" when the hive knows no public origin.
func RenderClankerNoticePreview(kind config.ClankerAction, custom string, linked []int, addendum, contributeURL string) string {
	switch kind {
	case config.ClankerActionClose:
		return FillClankerContributeURL(renderClankerNotice(ClankerRequestedCloseNoticeMarker, custom, defaultClankerCloseMessageFor(linked), linked, addendum), contributeURL)
	default:
		return FillClankerContributeURL(renderClankerNotice(ClankerRequestedNoticeMarker, custom, defaultClankerParkMessagePlaceholder(linked), linked, addendum), contributeURL)
	}
}

// defaultClankerParkMessagePlaceholder fills the label placeholder the park
// default carries; the preview uses the default label.
func defaultClankerParkMessagePlaceholder(linked []int) string {
	return strings.ReplaceAll(defaultClankerParkMessageFor(linked), "{label}", config.DefaultClankerRequestedLabel)
}

// clankerCloseNotice is the one-shot comment on a closed PR.
func clankerCloseNotice(p config.ClankerPolicy, linked []int) string {
	return FillClankerContributeURL(renderClankerNotice(ClankerRequestedCloseNoticeMarker, p.CloseMessage, defaultClankerCloseMessageFor(linked), linked, p.Addendum), p.ContributeURL)
}

// clankerParkNotice is the one-shot comment on a parked PR.
func clankerParkNotice(p config.ClankerPolicy, linked []int) string {
	text := p.ParkMessage
	if strings.TrimSpace(text) == "" {
		text = strings.ReplaceAll(defaultClankerParkMessageFor(linked), "{label}", p.Label)
	}
	return FillClankerContributeURL(renderClankerNotice(ClankerRequestedNoticeMarker, text, "", linked, p.Addendum), p.ContributeURL)
}
