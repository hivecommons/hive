package github

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/gfi"
)

// unparkOwnerStepMarker tags a body the hive posted with `hive-open-issue
// comment --needs-decision` or `hive-open-issue issue --needs-decision`: the
// remaining step is one only the owner can do (hivecommons/hive#12334). The
// "What to reply" notice offers `/hive done` while the newest such text is
// unanswered and lists no lettered options.
const unparkOwnerStepMarker = "<!-- hive:owner-step -->"

// unparkAcceptedMarker tags the hive's reply to an accepted un-park command
// (`/hive approve`, `/hive decision`, `/hive done`) or dashboard release.
// Only such a reply answers an owner step; `/hive help`, the prose hint and
// the ai_author refusal leave the step open.
const unparkAcceptedMarker = "<!-- hive:unpark-accepted -->"

// unparkDoneDecision is the recorded decision for `/hive done`. The reply
// comment that carries it is the whole hand-off: the lane that next picks up
// the issue reads it, re-checks the owner's step and closes the issue once
// the fix is verified. No label or queue state encodes the decision.
const unparkDoneDecision = "the owner-only step is done; Hive re-checks it and closes the issue once the fix is verified"

// unparkMenu is what the "What to reply" notice and `/hive help` offer on one
// parked issue.
type unparkMenu struct {
	// options are the lettered options the issue offers, in order.
	options []string
	// optionText maps an option letter to a one-line summary of it.
	optionText map[string]string
	// optionSource is the html_url of the hive comment the options came
	// from; "" when they came from the issue body.
	optionSource string
	// optionsFromBody is true when options came from the issue body rather
	// than a hive comment. It is the provenance signal, not optionSource:
	// a comment read without its html_url still carries hive-authored text.
	optionsFromBody bool
	// recommended is the option the text recommends, or "" when none is named.
	recommended string
	// hasRecommendation is true when the issue states a recommendation.
	hasRecommendation bool
	// ownerStep is true when the issue is parked on a step only the owner can
	// do, so `/hive done` is offered.
	ownerStep bool
	// landedBy is the merged PR a park re-check note says landed the change
	// this issue asks for (parkRecheckLandedBy); `/fixed` is then the reply
	// offered first.
	landedBy string
	// releaseStep is the typed release proposal. The repo policy decides
	// whether `/hive approve` may execute it; without that opt-in it remains
	// descriptive metadata and the legacy manual-step menu is unchanged.
	releaseStep *IssueOwnerStep
	// asksDone is true when the owner-step text itself asks the owner to
	// reply `/hive done`; that reply is then the recommended one.
	asksDone bool
	// approveAnswered is true when an accepted `/hive approve` already
	// answered this same owner step and the hive parked it again: approving
	// did not do the step, so the menu recommends `/hive done` and offers
	// no `/hive approve` (Danathar/goodreads-mcp#443).
	approveAnswered bool
	// closesOnNextRun is true on a self-closing workflow issue
	// (gfi.ClosesOnNextRun): `/hive wait-for-run` is offered, leaving it for
	// its workflow's next run (hivecommons/hive#22381).
	closesOnNextRun bool
	// laterVoice is the newest comment by a person with write access,
	// posted after the text the menu read, that offers options (lettered or
	// numbered) or states a recommendation naming one (hivecommons/hive
	// #26502); nil when there is none. It never replaces the menu's own
	// options or recommendation — only the hive's own text does — but the
	// notice and the "Let hive decide" preview say the two differ.
	laterVoice *unparkLaterVoice
	// numberedOptions are the labels ("1"…"9") of the numbered options the
	// park text offers when it offers no lettered ones — the same fallback
	// IssueDecisionOptions reads — and numberedRecommended is the option it
	// recommends (hivecommons/hive#26502): the later-voice comparison and
	// the caution wording must work on numbered parks too, or "Let hive
	// decide" would keep approving an outdated recommendation there.
	numberedOptions     []string
	numberedRecommended string
	// numberedOptionText maps a numbered option label to its summary, the
	// numbered twin of optionText: the closed-PR caution reads the
	// recommended option's summary on a numbered park too, not only on a
	// lettered one (hivecommons/hive#26502).
	numberedOptionText map[string]string
	// workerOptions are the labels ("A"…"F") of the options a contributor
	// worker's own comment offers when neither the park text nor the numbered
	// fallback offers a choice (hivecommons/hive#27810) — the weakest source: agent
	// prose under a person's login, never quoted into hive-authored text and
	// named by label alone in a decision. workerRecommended is the option the
	// worker's own recommendation names; workerOptionText its summaries, the
	// list-line ones and the text between the letters of an inline "(a), (b)
	// and (c)" enumeration, so the delegate's safety rails read the option
	// prose either form carries.
	workerOptions     []string
	workerRecommended string
	workerOptionText  map[string]string
	// closedPRNote says the recommended option names a same-repo PR that is
	// closed (hivecommons/hive#26502); "" when it names none or none is
	// closed. Callers that can read PR state fill it in; the render
	// includes it verbatim.
	closedPRNote string
}

// unparkLaterVoice is the newest comment by a person with write access
// (OWNER, MEMBER or COLLABORATOR), posted after the text the menu read,
// that offers options or states a recommendation naming one
// (hivecommons/hive#26502). The thread may have moved past the park text,
// so the notice and the "Let hive decide" preview show both and say they
// differ instead of silently following the older one. Text from accounts
// without write access never becomes a later voice.
type unparkLaterVoice struct {
	// author is the comment author's login; url the comment's html_url.
	author, url string
	// letters are the lettered options the comment lists; numbers the
	// labels of the numbered ones. A comment lists one kind or the other.
	letters []string
	numbers []string
	// recommended is the offered option label (a letter or a number) that
	// the comment's recommendation names; "" when it names none.
	recommended string
	// against is the menu's recommended letter when the comment advises
	// against it and recommends no offered option instead.
	against string
	// differs is true when the comment's options or recommendation differ
	// from the menu's.
	differs bool
}

// optionLabels are the option labels the comment lists: its letters, else
// its numbers.
func (v *unparkLaterVoice) optionLabels() []string {
	if len(v.letters) > 0 {
		return v.letters
	}
	return v.numbers
}

// differsFrom reports whether the later comment's options or recommendation
// differ from the menu's: it lists other options, or names a recommended
// option other than the one the menu recommends. Naming an option where the
// menu names none counts as differing; naming none where the menu names one
// does not, because prose that merely contains the word "recommend" is not
// a recommendation the hive can compare.
func (v *unparkLaterVoice) differsFrom(m unparkMenu) bool {
	if v.against != "" {
		return true
	}
	if theirs := v.optionLabels(); len(theirs) > 0 && !sameUnparkOptionLabels(theirs, m.parkOptionLabels()) {
		return true
	}
	return v.recommended != "" && v.recommended != m.parkRecommended()
}

// parkOptionLabels are the option labels the park text offers: the lettered
// options when it lists any, else the numbered ones (the
// IssueDecisionOptions fallback for parks without lettered options). A
// contributor worker's own (the second fallback, hivecommons/hive#27810) are
// read only when the park text offers no choice, so they come first here: a
// park naming a single lettered option does not hide them.
func (m unparkMenu) parkOptionLabels() []string {
	if len(m.workerOptions) > 0 {
		return m.workerOptions
	}
	if len(m.options) > 0 {
		return m.options
	}
	return m.numberedOptions
}

// parkRecommended is the option label recommended for parkOptionLabels, from
// the same source.
func (m unparkMenu) parkRecommended() string {
	if len(m.workerOptions) > 0 {
		return m.workerRecommended
	}
	if len(m.options) > 0 {
		return m.recommended
	}
	return m.numberedRecommended
}

// sameUnparkOptionLabels reports whether a and b list the same option labels.
func sameUnparkOptionLabels(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	count := map[string]int{}
	for _, l := range a {
		count[l]++
	}
	for _, l := range b {
		count[l]--
		if count[l] < 0 {
			return false
		}
	}
	return true
}

// doneRecommended reports whether `/hive done` is the recommended reply:
// the issue waits on an owner step that either asks for `/hive done` or
// was already approved once without being done.
func (m unparkMenu) doneRecommended() bool {
	return m.ownerStep && (m.asksDone || m.approveAnswered)
}

// unparkAsksDone reports whether park text asks the owner to reply
// `/hive done`.
func unparkAsksDone(text string) bool {
	return strings.Contains(strings.ToLower(text), "/hive done")
}

// unparkMenuFromBody reads the menu from the issue body alone. An issue
// filed with `hive-open-issue issue --needs-decision` carries the owner-step
// marker in its body; it is an owner step when it lists no options.
func unparkMenuFromBody(issueBody string) unparkMenu {
	m := unparkMenu{options: unparkOptionLabels(issueBody), optionText: unparkOptionTexts(issueBody)}
	m.optionsFromBody = len(m.options) > 0
	m.hasRecommendation = unparkMentionsRecommendation(issueBody)
	if m.hasRecommendation {
		m.recommended = unparkRecommendedOption(issueBody, m.options)
	}
	m.ownerStep = isUnparkOwnerStepText(issueBody)
	if m.ownerStep {
		m.releaseStep = parseIssueOwnerStep(issueBody)
		m.asksDone = unparkAsksDone(issueBody)
	}
	return m
}

// isUnparkOwnerStepText reports whether text parks the issue on a step only
// the owner can do: it carries the marker and lists no lettered options (a
// comment parked with --needs-decision that lists options is a choice, not a
// manual step).
func isUnparkOwnerStepText(text string) bool {
	return hasOwnerStepMarker(text) && len(unparkOptionLabels(text)) == 0
}

// unparkMenuFor reads the menu from the issue body and from the hive's own
// comments. The body's owner-step marker counts only when the hive authored
// the issue. The newest hive comment that lists options wins over the body,
// because agents often post the options in a comment after filing, and the
// recommended option is read from the newest text that states a
// recommendation, so a body-level recommendation is never pinned onto
// options a later comment listed.
//
// An owner step the hive parks again after an accepted reply answered the
// earlier ask is read from its own text: the earlier options and
// recommendation were answered, so they do not carry over. When the
// accepted reply was a `/hive approve` on the same owner step, approving did
// not do it, and the menu says so (approveAnswered).
func (c *Client) unparkMenuFor(issueBody string, issueAuthor *gh.User, comments []*gh.IssueComment) unparkMenu {
	m := unparkMenuFromBody(issueBody)
	m.closesOnNextRun = gfi.ClosesOnNextRun(safeGetLogin(issueAuthor), issueBody)
	if !c.isHiveAccount(issueAuthor) {
		// Only a hive-authored body can park the issue on an owner step; the
		// author of any other issue could otherwise edit the marker in.
		m.ownerStep, m.releaseStep, m.asksDone = false, nil, false
	}
	recommendationSource := ""
	if m.hasRecommendation {
		recommendationSource = issueBody
	}
	ownerStep := m.ownerStep
	// pendingStep is the marker of the newest unanswered owner step;
	// approvedStep is the marker of the owner step an accepted `/hive
	// approve` answered. answered is true from an accepted reply until the
	// next owner-step park.
	pendingStep, approvedStep, answered := "", "", false
	if ownerStep {
		pendingStep = ownerStepMarkerRE.FindString(issueBody)
	}
	byID := make(map[int64]*gh.IssueComment, len(comments))
	for _, cm := range comments {
		if cm != nil && cm.GetID() != 0 {
			byID[cm.GetID()] = cm
		}
	}
	// readAt is the index of the newest hive comment the menu's options or
	// recommendation came from, or was voided by (a withdrawn park); -1
	// while the body is the newest such text. Only the hive's own text moves
	// it: a contributor worker's ask is untrusted and never does, and it is
	// reset to -1 when the menu reads a worker's ask, so a write-access
	// disagreement then counts wherever it was posted. laterCandidates
	// keeps the write-access comments that may name an option; the newest one
	// that sits after readAt and does name one becomes the menu's laterVoice.
	readAt := -1
	var laterCandidates []unparkLaterCandidate
	for i, cm := range comments {
		if cm == nil {
			continue
		}
		if !c.isHiveAccount(cm.GetUser()) {
			// A comment by a person with write access is not park text
			// (only the hive's own comments are), but the thread it sits in
			// may have moved past the text the menu reads: keep the ones
			// that offer options or mention a recommendation, so the notice
			// can say the two differ (hivecommons/hive#26502). Accounts
			// without write access stay untrusted, as before.
			if !trustedCommentAssociations[strings.ToUpper(strings.TrimSpace(cm.GetAuthorAssociation()))] {
				continue
			}
			letters := unparkOptionLabels(cm.GetBody())
			var numbers []string
			if len(letters) == 0 {
				numbers = numberedOptionLabels(cm.GetBody())
			}
			if len(letters) == 0 && len(numbers) == 0 && !unparkMentionsRecommendation(cm.GetBody()) {
				continue
			}
			laterCandidates = append(laterCandidates, unparkLaterCandidate{
				index: i, author: safeGetLogin(cm.GetUser()), url: cm.GetHTMLURL(),
				letters: letters, numbers: numbers, body: cm.GetBody(),
			})
			continue
		}
		body := cm.GetBody()
		if strings.Contains(body, unparkAcceptedMarker) {
			// Accepted command replies and dashboard release replies both
			// answer the step. Only command replies carry a per-comment
			// unparkReplyMarkerPrefix.
			if ownerStep && pendingStep != "" && c.unparkReplyAnswersApprove(body, byID) {
				approvedStep = pendingStep
			}
			ownerStep, pendingStep, answered = false, "", true
			m.releaseStep = nil
			m.asksDone, m.approveAnswered = false, false
			m.landedBy = ""
			continue
		}
		if strings.Contains(body, parkRecheckMarker) {
			// The re-check note is not park text: it names no options and
			// states no recommendation, but it may say the change landed.
			m.landedBy = parkRecheckLandedBy(body)
			continue
		}
		if strings.Contains(body, unparkReplyMarkerPrefix) {
			// `/hive help`, the prose hint and the ai_author refusal leave
			// the owner step open.
			continue
		}
		if strings.Contains(body, parkWithdrawnMarkerPrefix) {
			// The agent took its ask back: its options and recommendation
			// go with it, so a later park starts from its own text.
			ownerStep, pendingStep = false, ""
			m.releaseStep = nil
			m.asksDone, m.approveAnswered = false, false
			m.options, m.optionText, m.optionSource, m.optionsFromBody = nil, nil, "", false
			m.hasRecommendation, recommendationSource = false, ""
			readAt = i
			continue
		}
		if strings.Contains(body, unparkNoticeMarker) {
			continue
		}
		if delegatedecision.IsStalledComment(body, "") {
			// "Your decision hasn't taken effect" lists what the operator can
			// press next; those are not the options the issue offers.
			continue
		}
		if delegatedecision.IsDelegatedComment(body) {
			// The delegate's verdict on the park, not the park's own text:
			// a recommend-only "hive recommends: …" must not replace the
			// option the issue recommends, or `/hive approve` would switch
			// from "option A" to an unnamed recommendation between two
			// notices (Danathar/goodreads-mcp#440).
			continue
		}
		if hasOwnerStepMarker(body) {
			ownerStep = isUnparkOwnerStepText(body)
			m.releaseStep = nil
			m.asksDone, m.approveAnswered, pendingStep = false, false, ""
			if ownerStep {
				m.releaseStep = parseIssueOwnerStep(body)
				pendingStep = ownerStepMarkerRE.FindString(body)
				m.asksDone = unparkAsksDone(body)
				m.approveAnswered = approvedStep != "" && pendingStep == approvedStep
				if answered {
					// A re-park after an answered ask: what was answered
					// does not carry over to the new step.
					m.options, m.optionText, m.optionSource, m.optionsFromBody = nil, nil, "", false
					m.hasRecommendation, recommendationSource = false, ""
					readAt = i
				}
			}
			answered = false
		}
		if opts := unparkOptionLabels(body); len(opts) > 0 {
			m.options = opts
			m.optionText = unparkOptionTexts(body)
			m.optionSource = cm.GetHTMLURL()
			m.optionsFromBody = false
			readAt = i
		}
		if unparkMentionsRecommendation(body) {
			m.hasRecommendation, recommendationSource = true, body
			readAt = i
		}
	}
	m.recommended = unparkRecommendedOption(recommendationSource, m.options)
	m.ownerStep = ownerStep
	if len(m.options) < 2 {
		// The numbered fallback, as IssueDecisionOptions reads it: without
		// it the later-voice comparison would be lettered-only and "Let
		// hive decide" would keep approving an outdated recommendation on a
		// numbered park (hivecommons/hive#26502).
		src, _, at := c.numberedParkSource(issueBody, comments)
		if len(m.options) == 0 && src != "" {
			if opts := numberedDecisionOptions(src); len(opts) >= 2 {
				m.numberedOptions = numberedOptionLabels(src)
				m.numberedRecommended = numberedRecommendedOption(src, opts)
				m.numberedOptionText = make(map[string]string, len(opts))
				for _, o := range opts {
					m.numberedOptionText[o.Label] = o.Summary
				}
			}
			if at > readAt {
				// The numbered park text came from that hive comment (it
				// names no recommendation, so the loop above did not
				// advance readAt past it): a write-access comment before it
				// was read with the park, not after it, and only a comment
				// past it is a later voice.
				readAt = at
			}
		}
		if src == "" {
			// The worker fallback (hivecommons/hive#27810): a contributor
			// worker's own comment asked with options neither the body nor
			// the hive's own text offers. It is not park text — the notice
			// keeps quoting the park's own words — and, being untrusted, it
			// moves no read point: a comment by a person with write access
			// stays a later voice whether it was posted before or after the
			// ask, so the ask cannot silence a disagreement with it.
			if labels, texts, recommended, optionsAt := c.workerDecisionAsk(comments); labels != nil {
				m.workerOptions, m.workerOptionText, m.workerRecommended = labels, texts, recommended
				// None of these options came from hive text, so a read
				// point a hive comment set (a withdrawal, a park naming one
				// option), which a worker can bring about, must not hide an
				// older disagreement.
				readAt = -1
				// A write-access comment with a worker's marks may be the
				// worker repeating its ask or a person disagreeing through
				// worker tooling, so it stays a candidate and counts only
				// when it differs.
				for j := range laterCandidates {
					cand := &laterCandidates[j]
					cand.worker = c.workerDecisionComment(comments[cand.index])
					if cand.index == optionsAt {
						// The lists the options were read from cannot
						// differ from them; its recommendation still can.
						cand.letters, cand.numbers = nil, nil
					}
				}
			}
		}
	}
	m.laterVoice = laterVoiceFrom(laterCandidates, readAt, m)
	return m
}

// unparkLaterCandidate is one write-access comment the later-voice scan
// kept; the newest one that names an option becomes the menu's laterVoice.
type unparkLaterCandidate struct {
	// index is the comment's position in the listing; author and url
	// identify it, letters and numbers are the options it lists, body its
	// full text.
	index             int
	author, url, body string
	letters, numbers  []string
	// worker marks a comment with a contributor worker's marks, set only
	// when the menu reads a worker's ask (hivecommons/hive#27810).
	worker bool
}

// laterVoiceFrom picks the menu's later voice from the write-access
// candidates the scan kept: the newest one that sits after readAt and names
// an option — it lists options, states a recommendation that names one of
// the options either text offers, or advises against the recommended one.
// Prose that merely mentions a
// recommendation without naming an offered option is not a later voice, and
// it must not mask an earlier comment that did disagree
// (hivecommons/hive#26502). Neither does a worker-marked comment that agrees
// with the worker's ask (hivecommons/hive#27810).
func laterVoiceFrom(candidates []unparkLaterCandidate, readAt int, m unparkMenu) *unparkLaterVoice {
	for i := len(candidates) - 1; i >= 0; i-- {
		cand := candidates[i]
		if cand.index <= readAt {
			// Everything from here on was read with (or voided by) the park
			// text the menu read.
			break
		}
		v := &unparkLaterVoice{author: cand.author, url: cand.url, letters: cand.letters, numbers: cand.numbers}
		// The recommendation is parsed against the labels either text
		// offers, so "I now recommend B" (or "option 2") names it wherever
		// it is listed — and read from the recommendation phrase, so "A no
		// longer works, so I recommend B" recommends B, not the first
		// offered letter on the line.
		if unparkMentionsRecommendation(cand.body) {
			if v.recommended = unparkRecommendedOptionOnPhrase(cand.body, slices.Concat(m.options, m.workerOptions, cand.letters)); v.recommended == "" {
				offered := append(append([]string(nil), m.numberedOptions...), cand.numbers...)
				v.recommended = numberedRecommendedOptionLabel(cand.body, offered)
			}
		}
		if rec := m.parkRecommended(); v.recommended == "" && rec != "" && unparkAdvisesAgainst(cand.body, rec) {
			v.against = rec
		}
		if len(v.letters) == 0 && len(v.numbers) == 0 && v.recommended == "" && v.against == "" {
			// Names no option: not a later voice, and not a mask for an
			// earlier disagreement either.
			continue
		}
		v.differs = v.differsFrom(m)
		if cand.worker && !v.differs {
			continue
		}
		return v
	}
	return nil
}

// summaryFor is the ": summary" suffix for an option bullet, or "".
func (m unparkMenu) summaryFor(letter string) string {
	if t := m.optionText[letter]; t != "" {
		return ": " + t
	}
	return ""
}

// sourceLine points at the comment the options came from; "" for the body.
func (m unparkMenu) sourceLine() string {
	if m.optionSource == "" || len(m.options) == 0 {
		return ""
	}
	return fmt.Sprintf("The options are in [this comment](%s).\n", m.optionSource)
}

// laterVoiceWording names, for the later-voice caution, the differing
// comment and the text the menu read. A worker's comment is not park text,
// and it moves no read point, so the differing comment may be the older of
// the two (hivecommons/hive#27810).
func (m unparkMenu) laterVoiceWording() (comment, source, advice string) {
	if len(m.workerOptions) > 0 {
		return "another comment", "a worker's comment", "read the thread before replying."
	}
	return "a later comment", "the park text", "read the comment before replying: the replies below follow the older park text."
}

// laterVoiceLine is the caution the notice adds when a comment by a person
// with write access, posted after the text the menu read, offers options or
// a recommendation that differs (hivecommons/hive#26502): the notice shows
// both and says they differ, so one click cannot silently follow the older
// text. "" when there is nothing to say.
func (m unparkMenu) laterVoiceLine() string {
	v := m.laterVoice
	if v == nil || !v.differs {
		return ""
	}
	link, source, advice := m.laterVoiceWording()
	if v.url != "" {
		link = "[" + link + "](" + v.url + ")"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ %s by @%s (write access) ", link, v.author)
	m.writeLaterVoiceDifference(&b, source)
	b.WriteString(". They differ; " + advice)
	return b.String() + "\n"
}

// laterVoiceConflictText is the same difference in one line, for the
// "Let hive decide" preview and the refusal that leaves the choice to a
// person (hivecommons/hive#26502): what the later comment says, what the
// park text says, and the comment's URL. "" when there is no differing
// comment.
func (m unparkMenu) laterVoiceConflictText() string {
	v := m.laterVoice
	if v == nil || !v.differs {
		return ""
	}
	comment, source, _ := m.laterVoiceWording()
	var b strings.Builder
	fmt.Fprintf(&b, "%s by @%s (write access) ", comment, v.author)
	m.writeLaterVoiceDifference(&b, source)
	if v.url != "" {
		fmt.Fprintf(&b, " (%s)", v.url)
	}
	return b.String()
}

// writeLaterVoiceDifference appends what the later comment says and what the
// menu read, naming the menu's source with the given phrase. When both texts
// recommend the same option, the difference is in the option lists, so that
// is what it names — never "recommends option B, while the park text
// recommends option B".
func (m unparkMenu) writeLaterVoiceDifference(b *strings.Builder, source string) {
	v := m.laterVoice
	park, parkRec := m.parkOptionLabels(), m.parkRecommended()
	switch {
	case v.recommended != "" && parkRec != "" && v.recommended != parkRec:
		fmt.Fprintf(b, "recommends option %s, while %s recommends option %s", v.recommended, source, parkRec)
	case v.recommended != "" && parkRec == "":
		fmt.Fprintf(b, "recommends option %s, while %s names no recommendation", v.recommended, source)
	case v.against != "":
		fmt.Fprintf(b, "advises against option %s, while %s recommends it", v.against, source)
	case len(park) > 0:
		fmt.Fprintf(b, "lists options %s, while %s offers %s", strings.Join(v.optionLabels(), ", "), source, strings.Join(park, ", "))
	default:
		fmt.Fprintf(b, "lists options %s, while %s offers none", strings.Join(v.optionLabels(), ", "), source)
	}
}

// closedPRLine renders the caution that the recommended option names a
// closed PR (hivecommons/hive#26502).
func (m unparkMenu) closedPRLine() string {
	if m.closedPRNote == "" {
		return ""
	}
	return "⚠️ " + m.closedPRNote + "\n"
}

// bullets lists the commands for this menu with release execution disabled,
// preserving the default-off behavior for callers without repository policy.
func (m unparkMenu) bullets() string {
	return m.bulletsFor(false)
}

// unparkReply is one command the "What to reply" block offers.
type unparkReply struct {
	command, does string
	recommended   bool
}

// bulletsFor lists the commands after applying the repository's release policy.
func (m unparkMenu) bulletsFor(releaseOnApprove bool) string {
	return renderUnparkReplies(m.replies(releaseOnApprove))
}

func (m unparkMenu) replies(releaseOnApprove bool) []unparkReply {
	var out []unparkReply
	add := func(command, does string, recommended bool) {
		// When the change already landed, closing the issue is the one
		// recommended reply; the park's own recommendation predates it.
		out = append(out, unparkReply{command: command, does: does, recommended: recommended && m.landedBy == ""})
	}
	if m.landedBy != "" {
		out = append(out, unparkReply{command: "/hive close", does: "the change this issue asks for already landed in " + m.landedBy + "; close it as completed", recommended: true})
	}
	doneFirst := m.doneRecommended()
	if m.ownerStep {
		add("/hive done", "you did the step only you can do; Hive re-checks it and closes the issue once it is verified", doneFirst)
	}
	// addApprove offers `/hive approve`; it is never the recommended reply
	// when `/hive done` is.
	addApprove := func(does string, recommended bool) {
		add("/hive approve", does, recommended && !doneFirst)
	}
	switch {
	case releaseOnApprove && m.releaseStep != nil:
		add("/hive approve", fmt.Sprintf("Hive creates release `%s` from `%s`", m.releaseStep.Tag, m.releaseStep.Target), false)
		add("/hive note <your instructions>", "go ahead, following your instructions", false)
	case m.ownerStep && m.approveAnswered:
		// `/hive approve` already answered this step and did not do it.
		add("/hive note <your instructions>", "go ahead, following your instructions", false)
	case len(m.options) > 0 && m.recommended != "":
		addApprove("go with the recommendation (option "+m.recommended+")"+m.summaryFor(m.recommended), true)
		for _, opt := range m.options {
			if opt == m.recommended {
				continue
			}
			add("/hive decision "+opt, "go with option "+opt+m.summaryFor(opt), false)
		}
	case len(m.options) > 0 && m.hasRecommendation:
		// A recommendation is stated but names none of the listed options,
		// so no option is attributed to it; every option stays an explicit
		// decision.
		addApprove("go with the recommendation", true)
		for _, opt := range m.options {
			add("/hive decision "+opt, "go with option "+opt+m.summaryFor(opt), false)
		}
	case len(m.options) > 0:
		first := m.options[0]
		addApprove("go with option "+first+m.summaryFor(first), false)
		for _, opt := range m.options[1:] {
			add("/hive decision "+opt, "go with option "+opt+m.summaryFor(opt), false)
		}
	case m.hasRecommendation:
		addApprove("go with the recommendation", true)
		add("/hive note <your instructions>", "go ahead, following your instructions", false)
	default:
		add("/hive note <your instructions>", "go ahead, following your instructions", false)
	}
	if m.closesOnNextRun {
		add("/hive wait-for-run", "leave it for its workflow, which closes it after the next run passes; agents stay off it until a maintainer comments again", false)
	}
	// The two row actions every parked issue takes
	// (hivecommons/hive#27697): the comment commands match the dashboard's
	// row menu, so close and hold are offered on every row. When the change
	// already landed, the recommended `/hive close` bullet above is the
	// close offer; a second one would only repeat it.
	if m.landedBy == "" {
		add("/hive close <note>", "close this issue as completed; Hive clears its park labels", false)
	}
	add("/hive hold <note>", "hold it: agents stay off this issue until a person removes the hold", false)
	add("/hive help", "show these again", false)
	return out
}

// renderUnparkReplies renders one bullet per command, the recommended
// reply, when there is one, in bold.
func renderUnparkReplies(replies []unparkReply) string {
	var b strings.Builder
	for _, r := range replies {
		if r.recommended {
			fmt.Fprintf(&b, "- **`%s` → %s (recommended)**\n", r.command, r.does)
			continue
		}
		fmt.Fprintf(&b, "- `%s` → %s\n", r.command, r.does)
	}
	return b.String()
}

// unparkReplyBox renders title, the options' source line and the commands
// as a GitHub TIP alert: a green box GitHub themes for light and dark, so
// the replies stand out at the bottom of the issue.
func (m unparkMenu) unparkReplyBox(title string, releaseOnApprove bool) string {
	inner := title + "\n" + m.sourceLine() + m.laterVoiceLine() + m.closedPRLine() + m.bulletsFor(releaseOnApprove)
	var b strings.Builder
	b.WriteString("> [!TIP]\n")
	for _, line := range strings.Split(strings.TrimRight(inner, "\n"), "\n") {
		b.WriteString(strings.TrimRight("> "+line, " ") + "\n")
	}
	return b.String()
}

// approveDecision is what `/hive approve` accepts on this menu, worded as the
// "What to reply" notice words it, and false when there is nothing for it to
// accept: no recommendation and no options. Recording "go with the
// recommendation" there would hand the agent a decision that does not exist
// (projectbluefin/server#385, whose park ended "maintainers should decide
// whether to adopt this tooling or keep the existing model").
func (m unparkMenu) approveDecision() (string, bool) {
	switch {
	case len(m.options) > 0 && m.recommended != "":
		return "go with the recommendation (option " + m.recommended + m.summaryFor(m.recommended) + ")", true
	case m.hasRecommendation:
		return "go with the recommendation", true
	case len(m.options) > 0:
		return "go with option " + m.options[0] + m.summaryFor(m.options[0]), true
	}
	return "", false
}

// unparkApproveAnsweredReply answers `/hive approve` on an owner step an
// earlier `/hive approve` already answered: the hive parked it again because
// approving does not do a step only the owner can take, so a second approve
// would only repeat the loop (Danathar/goodreads-mcp#443).
const unparkApproveAnsweredReply = "`/hive approve` was already accepted for this step, and the hive parked the issue again because approving does not do a step only you can take. The issue stays parked. Do the step the newest park comment names, then reply `/hive done`; or reply `/hive note <your instructions>` to un-park it with your own instructions, or `/hive help` for the commands."

// unparkApproveNothingReply answers `/hive approve` on a park with no
// recommendation and no options; the park stays.
const unparkApproveNothingReply = "`/hive approve` accepts the recommendation a park names, and this one names none: neither the issue nor the hive's comments on it recommend an option. The issue stays parked. Reply `/hive note <your instructions>` to un-park it with your own instructions, or `/hive help` for the commands."

// unparkApproveAsDecisionNote explains why `/hive approve <instructions>`
// un-parked an issue whose park named no recommendation
// (hivecommons/hive#23246).
const unparkApproveAsDecisionNote = "This park named no recommendation, so your `/hive approve` instructions were handled as `/hive decision`."

// hasApproveInstructions reports whether `/hive approve` carried trailing
// instructions on its command line (beyond bare punctuation), so a park with
// no recommendation can record them as `/hive decision` instead of refusing
// and leaving the issue parked (hivecommons/hive#23246).
func (c unparkCommand) hasApproveInstructions() bool {
	if c.Kind != unparkCommandApprove {
		return false
	}
	for _, r := range c.Decision {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// unparkCommandDecisionText is the decision recorded for an accepted command.
func unparkCommandDecisionText(command unparkCommand) string {
	return unparkCommandDecisionTextFor(command, unparkMenu{})
}

// unparkCommandDecisionTextFor is unparkCommandDecisionText with the parked
// issue's menu, so `/hive decision <letter>` spells out the chosen option's
// text from unparkOptionTexts ("B: <text>") rather than recording only the
// bare letter (hivecommons/hive#23238).
func unparkCommandDecisionTextFor(command unparkCommand, menu unparkMenu) string {
	if command.Kind == unparkCommandDone {
		return unparkDoneDecision
	}
	if decision := strings.TrimSpace(command.Decision); decision != "" {
		if command.Kind == unparkCommandDecision {
			return menu.resolveDecision(decision)
		}
		return decision
	}
	return "go with the recommendation"
}

// parseDecisionOptionLetter extracts a chosen option letter (A-F) and any
// trailing maintainer note from a `/hive decision` string. It accepts a bare
// letter ("B", "b", "B."), an explicit "option <X>" form, and a letter
// followed by punctuation and a note ("B — reason", "B: reason", "B, reason").
// Plain space + prose ("A fix for the bug") is not matched so the article "A"
// is never mistaken for option A.
func parseDecisionOptionLetter(decision string) (letter, note string) {
	s := strings.TrimSpace(decision)
	if len(s) >= len("option ") && strings.EqualFold(s[:len("option ")], "option ") {
		s = strings.TrimSpace(s[len("option "):])
	}
	if s == "" {
		return "", ""
	}
	ch := strings.ToUpper(s[:1])
	if ch < "A" || ch > "F" {
		return "", ""
	}
	rest := s[1:]
	if rest == "" {
		return ch, ""
	}
	if strings.TrimSpace(strings.TrimLeft(rest, ".:)!")) == "" {
		return ch, ""
	}
	trimmedLeft := strings.TrimLeft(rest, " \t")
	for _, sep := range []string{"\u2014", "\u2013", "-", ":", ",", ";", ")", "."} {
		if strings.HasPrefix(trimmedLeft, sep) {
			return ch, strings.TrimSpace(trimmedLeft[len(sep):])
		}
	}
	return "", ""
}

// resolveDecision expands a lettered `/hive decision` using the option summary
// found in the issue body or newest options comment (hivecommons/hive#23238).
// Free-form decisions and letters with no summary are returned unchanged.
func (m unparkMenu) resolveDecision(decision string) string {
	decision = strings.TrimSpace(decision)
	letter, note := parseDecisionOptionLetter(decision)
	if letter == "" {
		return decision
	}
	text := m.optionText[letter]
	if text == "" {
		return decision
	}
	if note == "" {
		return letter + ": " + text
	}
	if strings.Contains(strings.ToLower(note), strings.ToLower(text)) {
		return letter + ": " + note
	}
	return letter + ": " + text + " - " + note
}

// UnparkDecisionInstruction renders the agent instruction for an issue that
// carries a standing accepted un-park decision (Issue.UnparkDecision,
// hivecommons/hive#23238). Returns "" when decision is empty.
func UnparkDecisionInstruction(decision string) string {
	decision = strings.TrimSpace(decision)
	if decision == "" {
		return ""
	}
	summary := formatUnparkDecisionSummary(decision)
	if !strings.HasSuffix(summary, ".") && !strings.HasSuffix(summary, "!") && !strings.HasSuffix(summary, "?") {
		summary += "."
	}
	return "A maintainer decided this issue: " + summary +
		" Carry out exactly that. If it says to close the issue, close it with `hive-open-issue close` and cite the decision. Do not re-park it or block it for the question it already answered."
}

// formatUnparkDecisionSummary prefixes a lettered decision ("B" or "B: <text>")
// with "option " so the prompt reads "option B: <text>". Free-form decisions
// and `/hive approve` summaries ("go with option A: …") are returned as-is.
func formatUnparkDecisionSummary(decision string) string {
	if len(decision) == 1 && decision[0] >= 'A' && decision[0] <= 'F' {
		return "option " + decision
	}
	if len(decision) >= 3 && decision[0] >= 'A' && decision[0] <= 'F' && decision[1] == ':' && decision[2] == ' ' {
		return "option " + decision
	}
	return decision
}

// unparkMentionsRecommendation reports whether text states a recommendation.
func unparkMentionsRecommendation(text string) bool {
	return strings.Contains(strings.ToLower(text), "recommend")
}

// unparkParenLetterRE is one parenthesized lettered option, "(a)" or "(B)",
// in an inline enumeration or on a recommendation line. The parenthesis makes
// the letter a reference to a listed option, so a lowercase "(c)" reads where
// a bare lowercase word never would — a worker writes "Recommended: (c)"
// (hivecommons/hive#27810).
var unparkParenLetterRE = regexp.MustCompile(`(?i)\(([a-f])\)`)

// unparkRejectedOptionRE is an option a line advises against: "I don't
// recommend (c)", "no longer recommend option C", "recommend against (c)",
// "(b), not (c)". Only adverbs and the words of the advice may sit between the
// negator and the letter, so "if not, (a)" rejects nothing. A bare letter must
// be uppercase. The em-dash and en-dash are spelled as above.
var unparkRejectedOptionRE = regexp.MustCompile(`(?i)(?:\bnot|\bcannot|n['’]t|\bnever|\bno longer|\brecommend\w*[\s*_]+against)` +
	`(?:[\s*_]+(?:\w+ly|be|to|yet|even|ever|recommend\w*|go|going|with|using|choosing|picking|taking))*` +
	`[\s*_]*[:\x{2014}\x{2013}-]?[\s*_]*(?:(?:option|choice|alternative)[\s*_]*)?(?:\(([a-f])\)|(?-i:([A-F]))\b)`)

// unparkStripRejected blanks the letter of every option line advises against,
// so no reader takes it for the recommendation, and returns those letters.
func unparkStripRejected(line string) (stripped string, rejected []string) {
	b := []byte(line)
	for _, m := range unparkRejectedOptionRE.FindAllStringSubmatchIndex(line, -1) {
		at := max(m[2], m[4]) // the other capture is -1
		rejected = append(rejected, strings.ToUpper(line[at:at+1]))
		b[at] = '_'
	}
	return string(b), rejected
}

// unparkAdvisesAgainst reports whether a line of text that mentions a
// recommendation advises against option.
func unparkAdvisesAgainst(text, option string) bool {
	for _, line := range strings.Split(text, "\n") {
		if !unparkMentionsRecommendation(line) {
			continue
		}
		if _, rejected := unparkStripRejected(line); slices.Contains(rejected, option) {
			return true
		}
	}
	return false
}

// unparkRecommendedOption returns the option letter named on the first line
// of text that mentions a recommendation, e.g. "Recommendation: option A.",
// "My recommendation is **B**" or "Recommended: (c)". Only letters among
// options count.
func unparkRecommendedOption(text string, options []string) string {
	if len(options) == 0 {
		return ""
	}
	offered := map[string]bool{}
	for _, opt := range options {
		offered[opt] = true
	}
	for _, line := range strings.Split(text, "\n") {
		if !unparkMentionsRecommendation(line) {
			continue
		}
		line, rejected := unparkStripRejected(line)
		// "Recommended: (c). A smaller change" names C, not the article.
		if rejected != nil || unparkParenLetterRE.MatchString(line) {
			if letter := unparkRecommendedOptionOnPhrase(line, options); letter != "" {
				return letter
			}
		}
		if rejected != nil {
			// Only the phrase can say what a line that dismisses an option
			// recommends instead.
			continue
		}
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if offered[tok] {
				return tok
			}
		}
		for _, m := range unparkParenLetterRE.FindAllStringSubmatch(line, -1) {
			if letter := strings.ToUpper(m[1]); offered[letter] {
				return letter
			}
		}
	}
	return ""
}

// unparkRecommendationLetterRE names a lettered option on a recommendation
// line, anchored on the phrase the way numberedOptionRefRE anchors a number:
// "option B", "choice C", or a bare letter right after the word
// ("Recommendation: A.", "I recommend **B**"). A letter elsewhere in the line
// is not the recommendation, so "A no longer works, so I recommend B"
// recommends B; a lowercase capture ("recommend a pause") never matches the
// uppercase offered labels. The em-dash and en-dash in the phrase's optional
// separator are spelled \x{2014} and \x{2013} so this file keeps zero literal
// dashes beyond the ratchet's baseline (prosefilter's emit guard).
var unparkRecommendationLetterRE = regexp.MustCompile(`(?i)\b(?:option|choice|alternative)\s*\**\s*([A-F])\b|\brecommend\w*(?:\s+is)?\s*[:\x{2014}\x{2013}-]?\s*\**\s*([A-F])\**(?:[.):,;]|\s|$)`)

// unparkRecommendedOptionOnPhrase reads the recommendation for a person's
// later comment (hivecommons/hive#26502): like unparkRecommendedOption, but
// the letter must sit on the recommendation phrase rather than being the
// first offered letter on the line. First-token-wins would read "A no longer
// works, so I recommend B" as recommending A — when the park recommends A,
// the caution the whole feature exists for would be silently missed, and when
// the park recommends B it would fire naming the wrong option. The same holds
// when the dismissed option is named by word: "Option A no longer works, so I
// recommend B" must read B. So a letter right on the phrase (the second
// capture group) always wins, and a letter riding on an option word (the
// first group, "I recommend option C") counts only past a recommend word:
// before it, "Option A no longer works" names the option being dismissed,
// not the one chosen.
func unparkRecommendedOptionOnPhrase(text string, options []string) string {
	if len(options) == 0 {
		return ""
	}
	offered := map[string]bool{}
	for _, opt := range options {
		offered[opt] = true
	}
	for _, line := range strings.Split(text, "\n") {
		if !unparkMentionsRecommendation(line) {
			continue
		}
		line, _ = unparkStripRejected(line)
		// "I recommend (b)" names B the way "I recommend B" does.
		line = unparkParenLetterRE.ReplaceAllStringFunc(line, func(s string) string { return strings.ToUpper(s[1:2]) })
		matches := unparkRecommendationLetterRE.FindAllStringSubmatchIndex(line, -1)
		for _, m := range matches {
			if m[4] >= 0 && offered[line[m[4]:m[5]]] {
				return line[m[4]:m[5]]
			}
		}
		recAt := strings.LastIndex(strings.ToLower(line), "recommend")
		for _, m := range matches {
			if m[2] >= 0 && m[0] > recAt && offered[line[m[2]:m[3]]] {
				return line[m[2]:m[3]]
			}
		}
	}
	return ""
}

// unparkBoldOptionLetter reads a bold lettered option such as "**A.** text",
// "**B. Keep latest**", "- **C)** text" or "**D** — text".
func unparkBoldOptionLetter(line string) string {
	s := strings.TrimLeft(strings.TrimSpace(line), "-+ \t")
	if !strings.HasPrefix(s, "**") || len(s) < 4 {
		return ""
	}
	s = s[2:]
	letter := s[:1]
	if letter < "A" || letter > "F" {
		return ""
	}
	rest := s[1:]
	if strings.ContainsAny(rest[:1], ".):") {
		return letter
	}
	if strings.HasPrefix(rest, "**") {
		after := strings.TrimSpace(rest[2:])
		for _, sep := range []string{"—", "–", "-", ":", "."} {
			if strings.HasPrefix(after, sep) {
				return letter
			}
		}
	}
	return ""
}

// unparkPlainOptionAt reads a plain lettered option on a list item or
// heading, such as "- A: Keep the rule", "* B. text", "+ C) text" or
// "## D — text". It returns the line from the letter on, or "" when the line
// is not one. The list marker is required, so a prose "A: yes" answer line or
// a sentence opening "A." is never read as an option.
func unparkPlainOptionAt(line string) string {
	s := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(s, "#"):
		s = strings.TrimLeft(s, "#")
	case strings.HasPrefix(s, "-"), strings.HasPrefix(s, "*"), strings.HasPrefix(s, "+"):
		s = s[1:]
	default:
		return ""
	}
	if s == "" || (s[0] != ' ' && s[0] != '\t') {
		return ""
	}
	s = strings.TrimLeft(s, " \t")
	if len(s) < 2 || s[0] < 'A' || s[0] > 'F' {
		return ""
	}
	after := s[1:]
	if strings.ContainsAny(after[:1], ".:)") && (len(after) == 1 || after[1] == ' ' || after[1] == '\t') {
		return s
	}
	for _, sep := range []string{" — ", " – ", " - "} {
		if strings.HasPrefix(after, sep) {
			return s
		}
	}
	return ""
}

// unparkParenOptionAt reads a parenthesized lettered option at the start of
// a line, after any list marker and bold markers: "(a) Submit to Flathub by
// hand", "**(b) The fallback the spike names:**", "- (c) text" or "(A)
// text". It returns the line from the letter on, or "" when the line is not
// one. No list marker is required — the parenthesis names the letter the way
// "Option A:" does — so a list written as "(a)", "(b)", "(c)" is read
// (hivecommons/hive#27810); a letter followed by anything but ")" is not
// one, and neither is a line whose "(x)" carries no text.
func unparkParenOptionAt(line string) string {
	s := strings.TrimLeft(strings.TrimSpace(line), "-*# \t")
	s = strings.TrimPrefix(s, "**")
	if len(s) < 4 || s[0] != '(' {
		return ""
	}
	if upper := strings.ToUpper(s[1:2]); upper < "A" || upper > "F" {
		return ""
	}
	if s[2] != ')' {
		return ""
	}
	after := s[3:]
	if after[0] != ' ' && after[0] != '\t' && !strings.HasPrefix(after, "**") {
		return ""
	}
	return s[1:]
}

// ownerStepCommentBody tags a body that parks its issue with
// --needs-decision (a new issue or a comment on an existing one), so the
// "What to reply" notice can offer `/hive done`.
func ownerStepCommentBody(body string, needsDecision bool) string {
	if !needsDecision || hasOwnerStepMarker(body) {
		return body
	}
	return body + "\n\n" + unparkOwnerStepMarker
}
