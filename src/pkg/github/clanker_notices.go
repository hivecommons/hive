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

// defaultClankerCloseMessage is the built-in close notice wording. The
// linked-issues sentence sits on its own line so it can be dropped whole
// when the PR links no issue.
const defaultClankerCloseMessage = "Thanks for the pull request. This repository takes changes from people outside the project only through its contributor relay, so this PR has been closed.\n\n" +
	"It is linked to {linked_issues}.\n\n" +
	"Start on {contribute_url}: sign in with GitHub there and connect your relay.\n\n" +
	"To contribute through the relay, follow {relay_setup_url}. You can also open an issue describing the change instead, and the project will pick it up from there."

// defaultClankerParkMessage is the built-in park notice wording: today's
// notice, with the relay link rendered through the placeholder so the custom
// and default texts share one renderer.
const defaultClankerParkMessage = "Thanks for the PR. This hive only works changes from outside the project when they come through its contributor relay, " +
	"so this PR is parked with the `{label}` label until it is resubmitted through the relay or a maintainer removes the label.\n\n" +
	clankerRequestedPointer + "\n\n" +
	"Start on {contribute_url}: sign in with GitHub there and connect your relay."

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
// reset control. The close template carries {linked_issues} and
// {relay_setup_url}; the park template carries {label} and the relay link.
func ClankerNoticeDefaultText(kind config.ClankerAction) string {
	if kind == config.ClankerActionClose {
		return defaultClankerCloseMessage
	}
	return defaultClankerParkMessage
}

// RenderClankerNoticePreview renders a notice exactly as it would be posted,
// for the dashboard's preview control. It posts nothing. contributeURL is
// this hive's contributor page, or "" when the hive knows no public origin.
func RenderClankerNoticePreview(kind config.ClankerAction, custom string, linked []int, addendum, contributeURL string) string {
	switch kind {
	case config.ClankerActionClose:
		return FillClankerContributeURL(renderClankerNotice(ClankerRequestedCloseNoticeMarker, custom, defaultClankerCloseMessage, linked, addendum), contributeURL)
	default:
		return FillClankerContributeURL(renderClankerNotice(ClankerRequestedNoticeMarker, custom, defaultClankerParkMessagePlaceholder(), linked, addendum), contributeURL)
	}
}

// defaultClankerParkMessagePlaceholder fills the label placeholder the park
// default carries; the preview uses the default label.
func defaultClankerParkMessagePlaceholder() string {
	return strings.ReplaceAll(defaultClankerParkMessage, "{label}", config.DefaultClankerRequestedLabel)
}

// clankerCloseNotice is the one-shot comment on a closed PR.
func clankerCloseNotice(p config.ClankerPolicy, linked []int) string {
	return FillClankerContributeURL(renderClankerNotice(ClankerRequestedCloseNoticeMarker, p.CloseMessage, defaultClankerCloseMessage, linked, p.Addendum), p.ContributeURL)
}

// clankerParkNotice is the one-shot comment on a parked PR.
func clankerParkNotice(p config.ClankerPolicy, linked []int) string {
	text := p.ParkMessage
	if strings.TrimSpace(text) == "" {
		text = strings.ReplaceAll(defaultClankerParkMessage, "{label}", p.Label)
	}
	return FillClankerContributeURL(renderClankerNotice(ClankerRequestedNoticeMarker, text, "", linked, p.Addendum), p.ContributeURL)
}
