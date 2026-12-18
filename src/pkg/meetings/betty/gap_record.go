package betty

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/actions"
	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// GapSink is the gap store as the engine sees it.
type GapSink interface {
	Record(rec GapRecord) (Gap, bool, error)
	MarkFiled(id, itemRef string) error
}

// GapFiler opens the GitHub issue that closes a gap and returns its
// reference (the issue URL). The meeting engine never talks to GitHub
// itself; cmd/hive supplies the filer.
type GapFiler interface {
	FileGap(ctx context.Context, g Gap) (ref string, err error)
}

// GapCommenter is a filer that can bump an existing issue when the same
// gap is seen again, instead of opening a duplicate.
type GapCommenter interface {
	CommentGap(ctx context.Context, g Gap) error
}

// DefaultGapFileTimeout bounds one issue creation or comment.
const DefaultGapFileTimeout = 30 * time.Second

// gapSeenCommentEvery is how many repeats of a filed gap pass between
// comments on its issue; the second sighting is always noted.
const gapSeenCommentEvery = 10

// shouldCommentGap reports whether a repeat of a filed gap should be noted
// on its issue.
func shouldCommentGap(g Gap) bool {
	if g.Status != GapFiled || g.ItemRef == "" || g.Seen < 2 {
		return false
	}
	return g.Seen == 2 || g.Seen%gapSeenCommentEvery == 0
}

// recordGapIfUnanswered classifies one turn and, when it is recordable,
// records it and files the work that closes it. A provider failure is
// bucketed into one reliability window rather than filed per question. It
// never blocks the meeting: the record and the filing run on a goroutine.
func (e *Engine) recordGapIfUnanswered(p *pending, t Turn) {
	if e.d.Gaps == nil || !e.gapWorthy(p) {
		// Only a question or a substantive request is a gap; her own
		// chit-chat is not.
		return
	}
	u := ClassifyUnanswered(t)
	if u.Reason == ReasonProviderFailure {
		e.recordProviderFailure(p, t.ModelErr)
		return
	}
	if !u.Record() {
		return
	}
	question := gapQuestion(p)
	if question == "" {
		return
	}
	rec := e.gapRecord(question, u.Reason, p.outcomes, u.File, gapKind(p))
	go func() {
		g, needs, err := e.d.Gaps.Record(rec)
		if err != nil {
			e.log.Warn("[meetings] knowledge gap not recorded", "error", err)
			return
		}
		e.afterRecord(g, needs)
	}()
}

// afterRecord files a new gap, or notes a repeat on the issue that already
// tracks it.
func (e *Engine) afterRecord(g Gap, needs bool) {
	if needs {
		e.fileGap(g)
		return
	}
	c, ok := e.d.GapFiler.(GapCommenter)
	if !ok || !shouldCommentGap(g) {
		return
	}
	ctx, cancel := context.WithTimeout(e.context(), DefaultGapFileTimeout)
	defer cancel()
	if err := c.CommentGap(ctx, g); err != nil {
		e.log.Info("[meetings] gap repeat not noted on its issue", "gap", g.ID, "error", err)
	}
}

// recordProviderFailure buckets one model-provider failure into a deduped
// reliability window (provider + hour), so a rate-limit hour opens one
// reliability issue, not one per question.
func (e *Engine) recordProviderFailure(p *pending, err error) {
	provider := gapProvider(err)
	window := e.d.Now().UTC().Truncate(gapReliabilityWindow)
	question := provider + " " + window.Format(time.RFC3339)
	rec := e.gapRecord(question, ReasonProviderFailure, p.outcomes, true, gapKind(p))
	go func() {
		g, needs, err := e.d.Gaps.Record(rec)
		if err != nil {
			e.log.Warn("[meetings] provider failure not recorded", "error", err)
			return
		}
		e.afterRecord(g, needs)
	}()
}

// recordResearchGap records a research follow-up that carried no usable
// answer: a result the research agent flagged as truncated, or a truncated or
// empty summary, is a pipeline defect, an explicit "could not find" is a
// knowledge gap. The text is the research summary, not the meeting
// transcript.
func (e *Engine) recordResearchGap(query string, res ResearchResult, voice bool) {
	if e.d.Gaps == nil {
		return
	}
	query = strings.TrimSpace(query)
	reason := researchResultGapReason(res)
	if query == "" || reason == "" {
		return
	}
	kind := "chat"
	if voice {
		kind = "voice"
	}
	rec := e.gapRecord(query, reason, nil, true, kind)
	go func() {
		g, needs, err := e.d.Gaps.Record(rec)
		if err != nil {
			e.log.Warn("[meetings] research gap not recorded", "error", err)
			return
		}
		e.afterRecord(g, needs)
	}()
}

func (e *Engine) gapRecord(question string, reason GapReason, sources []SourceOutcome, file bool, kind string) GapRecord {
	return GapRecord{
		Question: question, Reason: reason, Sources: sources, File: file,
		MeetingID: e.d.MeetingID, Platform: e.d.Platform, HiveID: e.d.HiveID, Kind: kind,
	}
}

// gapWorthy reports whether a turn is a question or a substantive request,
// so a failed answer becomes a gap. An addressed request that is not phrased
// as a question ("tell me what hive is all about") still counts when it
// carries a real ask; a one-word hello does not.
//
// A line nobody addressed to her is overheard conversation between people,
// not a question asked of her: it is never a gap, however it reads (in a
// multi-person meeting "Hey James, how are you?" contains a "?" but is not
// for her). A line that is greeting, apology, farewell, acknowledgement or
// other small talk is not a gap either, even when it was misheard as
// addressed or carries a rhetorical question mark.
//
// Two more kinds of talk between people reach her in a 1:1 or as a follow-up
// and are not gaps: a check of what the others can see or hear ("are hey are
// you seeing this", #21617), and a spoken remark that never named her and
// asks nothing ("us east started about four minutes ago", #21618).
//
// A spoken statement dictated to her is not a gap either, even when it named
// her and even when speech-to-text put a "?" on it: "Betty, Jonas, 9:30,
// Albany, California, quorum repo" is meeting logistics, asks nothing, and
// no source could answer it (#21913). Filing it would also publish a name, a
// time and a place on a public issue. Only the words decide: an interrogative
// opener or a request word. A line that merely ends in "?" and names someone
// else in the room is dictation too.
func (e *Engine) gapWorthy(p *pending) bool {
	if !p.addressed {
		return false
	}
	q := gapQuestion(p)
	if isSmallTalk(p.line.Text) || isSmallTalk(q) {
		return false
	}
	// A bare "can you confirm the final details" is a conversational turn,
	// not a knowledge question: she reads back what she heard or asks which
	// details, and nothing is filed (#21914).
	if bareConfirmationRequest(q) {
		return false
	}
	if perceptionCheck.MatchString(strings.Join(words(q), " ")) {
		return false
	}
	if p.line.Spoken && !hasAskWord(q) {
		if !e.isQuestion(p) || e.namesOther(q) {
			return false
		}
	}
	return len(words(p.trig.Rest)) >= minQuestionWords || e.isQuestion(p)
}

// perceptionCheck matches a whole line that only asks whether the others can
// see or hear something, with any stuttered lead-in. It is anchored at both
// ends, so a question that goes on ("can you see this error in the release
// job") does not match.
var perceptionCheck = regexp.MustCompile(`^(?:(?:hey|so|ok|okay|um|uh|are|can|do) )*(?:are|can|do) (?:you|y'all) (?:guys |all )?(?:see|seeing|hear|hearing) (?:this|that|it|me|us|my screen)$`)

// askWords mark a request or an indirect question anywhere in a line, since
// speech-to-text often drops the "?" and people lead in before asking. The
// imperative verbs let a spoken request that is not phrased as a question
// ("walk me through the hotfix release policy") still count as an ask.
var askWords = map[string]bool{
	"what": true, "what's": true, "whats": true, "why": true, "how": true, "how's": true, "hows": true,
	"when": true, "where": true, "where's": true, "wheres": true, "which": true, "who": true, "who's": true, "whos": true,
	"tell": true, "explain": true, "show": true, "give": true, "find": true, "check": true, "look": true,
	"summarize": true, "summarise": true, "remind": true, "help": true, "please": true,
	"need": true, "wonder": true, "wondering": true, "question": true,
	"walk": true, "describe": true, "compare": true, "outline": true, "define": true,
	"investigate": true, "debug": true,
}

// carriesAsk reports whether a line reads as a question or a request.
func carriesAsk(text string) bool {
	if IsQuestion(text) {
		return true
	}
	return hasAskWord(text)
}

// hasAskWord reports whether the words ask something, ignoring punctuation:
// an interrogative opener or a request word. A trailing "?" alone does not
// count, so a dictated statement that speech-to-text punctuated as a
// question is still a statement.
func hasAskWord(text string) bool {
	w := words(text)
	if len(w) > 0 && interrogatives[w[0]] {
		return true
	}
	for _, x := range w {
		if askWords[x] {
			return true
		}
	}
	return false
}

// namesOther reports whether text names another person heard in the meeting.
// A spoken line that names them and asks nothing is a remark dictated to the
// room, not a question of her (#21913).
func (e *Engine) namesOther(text string) bool {
	w := normalize(words(text))
	for _, name := range e.otherNames() {
		nw := words(name)
		if len(nw) == 0 {
			continue
		}
		for i := 0; i+len(nw) <= len(w); i++ {
			if hasPrefix(w[i:], nw) {
				return true
			}
		}
	}
	return false
}

// gapQuestion is the question as asked: the corrected addressed request, or
// the line itself.
func gapQuestion(p *pending) string {
	if q := strings.TrimSpace(p.trig.Rest); q != "" {
		return q
	}
	return strings.TrimSpace(p.line.Text)
}

// gapKind is how the question was asked: voice for a spoken transcript
// line, chat otherwise.
func gapKind(p *pending) string {
	if p.line.Spoken {
		return "voice"
	}
	return "chat"
}

// fileGap files a gap as a GitHub issue through the hive's filer, so the
// hive's own agents can add the missing knowledge, fix the direct source or
// fix the pipeline. When no issue can be opened (no repo or no GitHub) the
// meeting's action queue is the Inbox/dashboard mirror. Betty never fills a
// gap herself.
func (e *Engine) fileGap(g Gap) {
	if e.d.GapFiler != nil {
		ctx, cancel := context.WithTimeout(e.context(), DefaultGapFileTimeout)
		ref, err := e.d.GapFiler.FileGap(ctx, g)
		cancel()
		if err == nil && ref != "" {
			e.markFiled(g, ref)
			return
		}
		e.log.Info("[meetings] gap issue not opened; using the dashboard mirror", "gap", g.ID, "error", err)
	}
	// Secondary mirror: a draft in the meeting action queue (the Inbox and
	// dashboard), for a hive with no repo or no GitHub connection.
	sink := e.act.sink
	if sink == nil {
		return
	}
	st := sink.Settings()
	if !st.Enabled || !st.Allows(actions.TypeIssue) || st.ResolveRepo(actions.TypeIssue, "") == "" {
		e.log.Debug("[meetings] gap left open; no issue and no mirror path", "gap", g.ID)
		return
	}
	d, err := sink.Submit(actions.Draft{
		Type:    actions.TypeIssue,
		Title:   GapIssueTitle(g),
		Body:    GapIssueBody(g),
		Request: SanitizeGapText(g.Question),
	})
	if err != nil {
		e.log.Info("[meetings] gap not filed", "gap", g.ID, "error", err)
		return
	}
	e.markFiled(g, d.ID)
}

func (e *Engine) markFiled(g Gap, ref string) {
	if err := e.d.Gaps.MarkFiled(g.ID, ref); err != nil {
		e.log.Warn("[meetings] gap not marked filed", "gap", g.ID, "error", err)
	}
}

func (e *Engine) context() context.Context {
	if e.ctx != nil {
		return e.ctx
	}
	return context.Background()
}

// gapProvider names the model provider behind a failure, from the
// rate-limit error when it says.
func gapProvider(err error) string {
	var rl *meetllm.RateLimitError
	if errors.As(err, &rl) && strings.TrimSpace(rl.Backend) != "" {
		return rl.Backend
	}
	return "model"
}

// gapIntent is a short label for what the question wanted, for the filed
// work item's context.
func gapIntent(question string) string {
	switch {
	case IsHiveStatusQuestion(question):
		return "hive-status"
	case IsMeetingHistoryQuestion(question):
		return "meeting-history"
	case docsQuestion(cleanQuery(question).Query):
		return "documentation"
	default:
		return "general"
	}
}
