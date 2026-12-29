package github

import (
	"regexp"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// IssueDecisionOptions reads the options a parked issue asks its owner to
// choose between, for "Let hive decide" (projectbluefin/utah#920): the
// lettered options the "What to reply" notice offers (the issue body, or the
// newest hive comment that lists them), else a numbered list a cue line
// introduces as alternatives ("Pick one:", "three competing delivery
// mechanisms:"), else the options a contributor worker's own comment offers
// (hivecommons/hive#27810). recommended is the label the same text
// recommends, "" when it names none. Fewer than two options reads as none.
func (c *Client) IssueDecisionOptions(issueBody string, issueAuthor *gh.User, comments []*gh.IssueComment) (options []delegatedecision.Option, recommended string) {
	m := c.unparkMenuFor(issueBody, issueAuthor, comments)
	// Options read from the body of an issue a non-hive account filed are
	// reporter-authored; the delegated decision names them by label only.
	bodyUntrusted := !c.isHiveAccount(issueAuthor)
	if len(m.options) >= 2 {
		for _, l := range m.options {
			options = append(options, delegatedecision.Option{Label: l, Summary: m.optionText[l], Untrusted: bodyUntrusted && m.optionsFromBody})
		}
		return options, m.recommended
	}
	// No lettered options: the newest park text with a numbered option list
	// wins, as for letters.
	source, fromBody, _ := c.numberedParkSource(issueBody, comments)
	if source != "" {
		options = numberedDecisionOptions(source)
		if fromBody && bodyUntrusted {
			for i := range options {
				options[i].Untrusted = true
			}
		}
		return options, numberedRecommendedOption(source, options)
	}
	// A contributor worker's own ask (hivecommons/hive#27810): its options
	// are agent prose under a person's login, so they read as untrusted
	// whoever filed the issue, and a decision names them by label alone.
	if len(m.workerOptions) >= 2 {
		options = make([]delegatedecision.Option, 0, len(m.workerOptions))
		for _, l := range m.workerOptions {
			text := m.workerOptionText[l]
			options = append(options, delegatedecision.Option{Label: l, Summary: text, Untrusted: true, Unread: text == ""})
		}
		return options, m.workerRecommended
	}
	return nil, ""
}

// workerDecisionComment reports whether cm is a contributor worker's own
// comment (hivecommons/hive#27810): written by an account that is not the
// hive's, that the embedder knows as a contributor (SetParkTextContributor,
// the provenance the park re-check reads — a relay worker comments from the
// contributor's own account, often with no write access), and carrying the
// worker's attribution trailer or identity footer anchored at the end of the
// body the way ParseAttributionTrailer anchors the trailer. Neither half is
// body text alone: the anchor keeps a quote-reply that preserves the footer
// under "> " prefixes from being read as the worker's, and the author gate
// keeps a pasted trailer from making any commenter the option source — so a
// person's hand-written comment stays a later voice (hivecommons/hive#26502).
// A true result does not rule out a person: worker tooling stamps the same
// trailer on what a maintainer sends through it, so laterVoiceFrom still
// hears a write-access comment that differs from the ask.
func (c *Client) workerDecisionComment(cm *gh.IssueComment) bool {
	if cm == nil || c.isHiveAccount(cm.GetUser()) {
		return false
	}
	if _, ok := ParseAttributionTrailer(cm.GetBody()); !ok && !attributionIdentityFooter.MatchString(cm.GetBody()) {
		return false
	}
	return c.isParkTextContributor(cm.GetUser().GetLogin())
}

// workerDecisionAsk reads the ask a contributor worker stated in its own
// comments (hivecommons/hive#27810, the forager#137 shape): the options of
// the newest worker comment that offers any, and the recommendation of the
// newest one that names one of them (they may be different comments). The
// ask is untrusted, so it moves no later-voice read point: a comment by a
// person with write access stays a later voice whether it was posted before
// or after the ask, and the ask cannot silence a disagreement with it. A
// withdrawn park takes the earlier ask with it. A worker's comment is not
// park text — the notice keeps quoting the park's own words — and its
// options carry no trust: they are agent prose under a person's login.
// optionsAt is the index of the comment the options were read from.
func (c *Client) workerDecisionAsk(comments []*gh.IssueComment) (labels []string, texts map[string]string, recommended string, optionsAt int) {
	withdrawnAt := -1
	for i, cm := range comments {
		if cm != nil && c.isHiveAccount(cm.GetUser()) && strings.Contains(cm.GetBody(), parkWithdrawnMarkerPrefix) {
			labels, texts, withdrawnAt = nil, nil, i
			continue
		}
		if !c.workerDecisionComment(cm) {
			continue
		}
		if l, t := workerCommentOptions(cm.GetBody(), comments); len(l) >= 2 {
			labels, texts, optionsAt = l, t, i
		}
	}
	offered := slices.Clone(labels)
	for i := len(comments) - 1; i > withdrawnAt && recommended == ""; i-- {
		if c.workerDecisionComment(comments[i]) {
			// Anchored on the phrase: in free agent prose the article in
			// "waiting on a recommendation. A reply…" is not option A.
			body := comments[i].GetBody()
			recommended = unparkRecommendedOptionOnPhrase(body, offered)
			// An older recommendation of an option a newer comment advises
			// against no longer stands.
			offered = slices.DeleteFunc(offered, func(l string) bool { return unparkAdvisesAgainst(body, l) })
		}
	}
	return labels, texts, recommended, optionsAt
}

// workerCommentOptions reads the options a worker's comment offers: the
// lettered list lines unparkOptionLabels reads ("Option A:", "- **B.**",
// "**(c) text"), else parenthesized letters enumerated inline on a line that
// offers them (hivecommons/hive#27810). texts carries each option's one-line
// summary, so the delegate's safety rails (irreversible, cross-repo,
// credential) read the option prose: the list line's own, or the inline
// stretch after its "(x)" plus that letter's list line in any comment of
// this thread the enumeration line links ("(a), (b) and (c) in [this
// comment](…)"). A letter with none of these is left out of texts.
func workerCommentOptions(body string, comments []*gh.IssueComment) (labels []string, texts map[string]string) {
	if labels = unparkOptionLabels(body); len(labels) >= 2 {
		return labels, unparkOptionTexts(body)
	}
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if labels, _ = parenEnumeratedOptions(line); labels == nil {
			continue
		}
		// The link says where the words are; it is not one option's words.
		_, inline := parenEnumeratedOptions(unparkCommentRefRE.ReplaceAllString(line, ""))
		texts = map[string]string{}
		for _, ref := range unparkCommentRefRE.FindAllStringSubmatch(line, -1) {
			for _, cm := range comments {
				if cm.GetHTMLURL() != ref[1] {
					continue
				}
				for letter, t := range unparkOptionTexts(cm.GetBody()) {
					texts[letter] = strings.TrimSpace(texts[letter] + " " + t)
				}
			}
		}
		for letter, t := range inline {
			texts[letter] = strings.TrimSpace(texts[letter] + " " + t)
		}
		return labels, texts
	}
	return nil, nil
}

// unparkCommentRefRE is a link to an issue comment, bare or in Markdown, with
// the word that introduces it; the capture is the comment's URL.
var unparkCommentRefRE = regexp.MustCompile(`(?i)(?:\b(?:in|from|see|per)\s+)?(?:\[[^\]]*\]\()?<?(https?://[^\s()<>\[\]]+#issuecomment-\d+)>?\)?`)

// parenEnumeratedOptions reads parenthesized lettered options enumerated
// inline on one line that offers them as alternatives: "The options are (a),
// (b) and (c)", "pick one: (A) keep it, (B) drop it, or (C) defer it"
// (hivecommons/hive#27810: a worker names its options this way). The cue is
// numberedOptionCueRE's, and the letters must run (a), (b), (c) … in order;
// a "(x)" that rides a recommendation phrase ("Recommended: (c)") names an
// option rather than being one, so it is skipped. Fewer than two options
// reads as none. texts maps each letter to the text between it and the next
// option on the line, cleaned like a list-line summary, so "pick one: (a)
// delete the data, (b) keep it" carries its prose to the rails a list line
// would reach it with; an option whose stretch is empty ("(a), (b) and
// (c)") is left out of texts.
func parenEnumeratedOptions(text string) (labels []string, texts map[string]string) {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if !numberedOptionCueRE.MatchString(line) {
			continue
		}
		var lineTexts map[string]string
		matches := unparkParenLetterRE.FindAllStringSubmatchIndex(line, -1)
		for j, m := range matches {
			letter := strings.ToUpper(line[m[2]:m[3]])
			if letter != string(rune('A'+len(labels))) { // #nosec G115 -- len(labels) counts letters parsed from one line; the rune is only compared with the captured letter
				continue
			}
			if unparkParenRecommendationIntroRE.MatchString(line[:m[0]]) {
				// The letter rides a recommendation phrase, so it names an
				// option ("Recommended: (c)") instead of being one: a
				// trailing recommendation cannot fabricate the next option
				// in the sequence.
				continue
			}
			end := len(line)
			if j+1 < len(matches) {
				// The next "(x)" on the line, in sequence or not, ends this
				// option's stretch: a trailing "Recommended: (a)" is not
				// option B's prose.
				end = matches[j+1][0]
			}
			labels = append(labels, letter)
			seg := line[m[1]:end]
			if at := unparkParenRecommendationIntroRE.FindStringIndex(seg); at != nil {
				// The recommendation phrase before the next "(x)" ends this
				// option's prose: "…, (b) keep it. Recommended: (c)." reads
				// "keep it." as B's summary.
				seg = seg[:at[0]]
			}
			if summary := parenEnumeratedSummary(seg); summary != "" {
				if lineTexts == nil {
					lineTexts = map[string]string{}
				}
				lineTexts[letter] = summary
			}
		}
		if len(labels) >= 2 {
			return labels, lineTexts
		}
		labels = nil
	}
	return nil, nil
}

// unparkParenRecommendationIntroRE is the phrase that makes a parenthesized
// letter a recommendation's reference to an option rather than an option
// itself: a recommend word, with its optional "is" and separator, immediately
// before the "(x)" — "Recommended: (c)", "I recommend **(b)**". It is the
// intro half of unparkRecommendationLetterRE's anchor
// (issue_unpark_menu.go), read against the text ending at one "(x)". The
// em-dash and en-dash of the optional separator are spelled \x{2014} and
// \x{2013} like that regex.
var unparkParenRecommendationIntroRE = regexp.MustCompile(`(?i)\brecommend\w*(?:\s+is)?\s*[:\x{2014}\x{2013}-]?\s*\**\s*$`)

// parenEnumeratedSummary cleans the stretch of a line between one inline
// option's "(x)" and the next: the list separators and connectors around an
// enumeration ("(a), (b) and (c)") trimmed before the ordinary option-summary
// cleaning, so "pick one: (a) delete the data, (b) keep it" reads "delete
// the data" as A's summary.
func parenEnumeratedSummary(seg string) string {
	seg = strings.TrimLeftFunc(seg, func(r rune) bool { return strings.ContainsRune(" \t,;:&", r) })
	for _, connector := range []string{"and ", "or "} {
		if len(seg) >= len(connector) && strings.EqualFold(seg[:len(connector)], connector) {
			seg = strings.TrimSpace(seg[len(connector):])
			break
		}
	}
	return unparkCleanOptionSummary(strings.TrimRight(seg, " \t,;"))
}

// numberedParkSource is the newest park text that offers numbered options —
// the issue body, or the newest hive comment that lists them — whether it is
// the body, and the index of the comment it was read from (-1 for the body;
// a withdrawn ask takes its options with it and leaves the index where the
// ask was withdrawn). The hive's own notices, replies and the delegate's
// verdicts are not park text. unparkMenuFor reads the same source for the
// later-voice comparison, so the "Let hive decide" conflict note cannot
// disagree with the options IssueDecisionOptions itself read, and the index
// tells it which comments were posted after the park text
// (hivecommons/hive#26502).
func (c *Client) numberedParkSource(issueBody string, comments []*gh.IssueComment) (source string, fromBody bool, at int) {
	at = -1
	if numberedDecisionOptions(issueBody) != nil {
		source, fromBody = issueBody, true
	}
	for i, cm := range comments {
		if cm == nil || !c.isHiveAccount(cm.GetUser()) {
			continue
		}
		body := cm.GetBody()
		switch {
		case strings.Contains(body, parkWithdrawnMarkerPrefix):
			source, fromBody, at = "", false, i
		case strings.Contains(body, unparkNoticeMarker), strings.Contains(body, unparkReplyMarkerPrefix),
			strings.Contains(body, unparkAcceptedMarker), strings.Contains(body, parkRecheckMarker),
			delegatedecision.IsDelegatedComment(body):
		case numberedDecisionOptions(body) != nil:
			source, fromBody, at = body, false, i
		}
	}
	return source, fromBody, at
}

// numberedOptionLabels lists the labels of the numbered options text offers.
func numberedOptionLabels(text string) []string {
	opts := numberedDecisionOptions(text)
	labels := make([]string, 0, len(opts))
	for _, o := range opts {
		labels = append(labels, o.Label)
	}
	return labels
}

// numberedRecommendedOptionLabel is numberedRecommendedOption over plain
// option labels rather than []delegatedecision.Option.
func numberedRecommendedOptionLabel(text string, offered []string) string {
	opts := make([]delegatedecision.Option, len(offered))
	for i, l := range offered {
		opts[i] = delegatedecision.Option{Label: l}
	}
	return numberedRecommendedOption(text, opts)
}

// numberedOptionItemRE is a numbered list item, "1. text" or "2) text",
// indented at most three spaces as Markdown allows.
var numberedOptionItemRE = regexp.MustCompile(`^ {0,3}([1-9])[.)][ \t]+(\S.*)$`)

// numberedOptionCueRE is a lead-in that makes the numbered list after it a
// set of alternatives rather than steps.
var numberedOptionCueRE = regexp.MustCompile(`(?i)\b(?:pick|choose|select)\s+(?:one|between|from|among)\b|\bone of\b|\b(?:options?|alternatives?|choices?)\b|\bcompeting\b|\bmutually exclusive\b|\beither\b`)

// numberedDecisionOptions reads the first numbered list in text that a cue
// line introduces as alternatives: the nearest non-blank line before item 1
// must read as one (numberedOptionCueRE). Items must run 1, 2, 3 … with only
// blank or indented continuation lines between them; a numbered list of
// steps ("What it cost: 1. eu-stack … 2. gdb …") has no such lead-in and is
// not read. Fenced code is skipped. Fewer than two items reads as none.
func numberedDecisionOptions(text string) []delegatedecision.Option {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	lead, fenced := "", false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		m := numberedOptionItemRE.FindStringSubmatch(line)
		if m == nil || m[1] != "1" || !numberedOptionCueRE.MatchString(lead) {
			if strings.TrimSpace(line) != "" {
				lead = line
			}
			continue
		}
		var opts []delegatedecision.Option
		j := i
		for ; j < len(lines); j++ {
			l := lines[j]
			if im := numberedOptionItemRE.FindStringSubmatch(l); im != nil {
				if im[1] != string(rune('1'+len(opts))) { // #nosec G115 -- len(opts) counts option lines parsed from one comment; the rune is only compared with the captured digit
					break
				}
				opts = append(opts, delegatedecision.Option{Label: im[1], Summary: unparkCleanOptionSummary(strings.ReplaceAll(im[2], "**", ""))})
				continue
			}
			if strings.TrimSpace(l) == "" || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") {
				continue
			}
			break
		}
		if len(opts) >= 2 {
			return opts
		}
		lead, i = line, j-1
	}
	return nil
}

// numberedOptionRefRE names a numbered option on a recommendation line:
// "option 2", "choice #3", or a bare number right after the word
// ("Recommendation: 2.", "I recommend **1**").
var numberedOptionRefRE = regexp.MustCompile(`(?i)\b(?:option|choice|alternative)\s*#?\s*([1-9])\b|\brecommend\w*(?:\s+is)?\s*[:—–-]?\s*\**\s*([1-9])\**(?:[.):,;]|\s|$)`)

// numberedRecommendedOption is the numbered option text recommends, read
// only from lines that mention a recommendation and only as an explicit
// option reference, so a stray number ("saves 3 hours") is never taken for
// a choice. "" when none of options is named.
func numberedRecommendedOption(text string, options []delegatedecision.Option) string {
	offered := map[string]bool{}
	for _, o := range options {
		offered[o.Label] = true
	}
	for _, line := range strings.Split(text, "\n") {
		if !unparkMentionsRecommendation(line) {
			continue
		}
		for _, m := range numberedOptionRefRE.FindAllStringSubmatch(line, -1) {
			for _, n := range m[1:] {
				if offered[n] {
					return n
				}
			}
		}
	}
	return ""
}

// IssueDecisionConflictNote describes, for the "Let hive decide" preview,
// the newest comment by a person with write access, posted after the text
// the options and the recommendation were read from, that offers different
// options or recommends a different option (hivecommons/hive#26502): ""
// when the thread has not moved past the park text. Text from accounts
// without write access never conflicts.
func (c *Client) IssueDecisionConflictNote(issueBody string, issueAuthor *gh.User, comments []*gh.IssueComment) string {
	return c.unparkMenuFor(issueBody, issueAuthor, comments).laterVoiceConflictText()
}
