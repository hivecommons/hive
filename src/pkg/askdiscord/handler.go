// Package askdiscord is the Discord front-end for Ask (#22099): people in a
// watched Discord channel mention the bot with a question and get the same
// cited, AI-labelled answer the dashboard Ask panel gives, through the same
// server-side askai path (direct, or the hub relay in hub mode). Only the
// question text leaves the hive; the Discord user is a hashed key for the
// per-person limits and never reaches Kapa.ai. Design: the "Discord
// front-end" section of src/docs/design/dashboard-ask-ai-help.md.
package askdiscord

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
)

const (
	// messageLimit keeps a reply under Discord's 2000-character cap.
	messageLimit = 1900
	// escalationEmoji marks a question the docs did not answer.
	escalationEmoji = "🙋"
	// AILabel is the line every answer carries (Discord small text).
	AILabel = "-# AI generated, may be wrong. Answers by Kapa.ai from the Hive docs."
	// maxInFlight bounds concurrent questions; more are dropped, which the
	// per-person and process-wide Ask limits would refuse anyway.
	maxInFlight = 8
	// maxTracked bounds the answer and channel-parent maps.
	maxTracked = 10000
	// minQuestionWords is the shortest text that reads as a question.
	minQuestionWords = 2
	// personKeyPrefix scopes the hashed person key to Discord ids.
	personKeyPrefix = "discord:"
)

// Notice is the first-use notice: posted and pinned in each watched text
// channel (and to be copied into a forum's guidelines), and the reply to a
// bare mention. Mentioning the bot under it is the explicit trigger that
// stands in for the panel's per-person consent dialog.
const Notice = "**Ask Hive** answers questions about using the hive from the Hive docs. " +
	"Mention me with your question; reply to one of my answers to follow up.\n" +
	"Only your question text is sent to Kapa.ai, an AI service; never your Discord name or id. " +
	"The maintainers of this project can read questions in their analytics. " +
	"Do not include secrets or private details: anything that looks like a password, token or key is refused and not sent. " +
	"Questions the docs cannot answer are flagged for the maintainers.\n" + AILabel

// Plain-language replies. None echoes the question.
const (
	msgRefused     = "This looks like it contains a password, token or key, so it was not sent. Delete your message, then ask again without it."
	msgTooLong     = "Ask a question of up to %d characters."
	msgEscalated   = "I flagged it for the maintainers."
	msgUnavailable = "Ask is unavailable right now. Try the docs: "
	msgChannelBusy = "This channel has had a lot of questions; try again in about %d minutes."
	msgUncertain   = "_The docs may not fully cover this._"
)

// mentionPattern matches user, role and channel mentions; they are ids of
// people and places, never part of a question.
var mentionPattern = regexp.MustCompile(`<(?:@[!&]?|#)[0-9]+>`)

// Discord is the slice of the REST API the handler uses (*discord.Bot).
type Discord interface {
	ReplyTo(channelID, messageID, content string) (string, error)
	AddReaction(channelID, messageID, emoji string) error
	SendMessageTo(channelID, content string) error
	ChannelRoot(channelID string) (string, error)
}

// Options configure a Handler.
type Options struct {
	Discord Discord
	// Asker returns the live asker, nil while Ask is off.
	Asker               func() askai.Asker
	ChannelIDs          []string
	EscalationChannelID string
	ChannelPerHour      int
	Logger              *slog.Logger
	Now                 func() time.Time
}

// Message is the part of a Discord MESSAGE_CREATE the handler reads.
type Message struct {
	ID        string `json:"id"`
	ChannelID string `json:"channel_id"`
	GuildID   string `json:"guild_id"`
	Content   string `json:"content"`
	Author    struct {
		ID  string `json:"id"`
		Bot bool   `json:"bot"`
	} `json:"author"`
	Mentions []struct {
		ID string `json:"id"`
	} `json:"mentions"`
	MessageReference *struct {
		MessageID string `json:"message_id"`
	} `json:"message_reference"`
}

type answerRef struct {
	person, conversation string
	expires              time.Time
}

type channelWindow struct {
	start    time.Time
	count    int
	toldBusy bool
}

// Handler turns watched-channel mentions into Ask requests.
type Handler struct {
	opts    Options
	watched map[string]bool
	logger  *slog.Logger
	now     func() time.Time
	sem     chan struct{}

	mu       sync.Mutex
	self     string
	parents  map[string]string
	answers  map[string]answerRef
	channels map[string]*channelWindow
}

// NewHandler builds a handler. self is the bot's user id; READY sets it too.
func NewHandler(o Options, self string) *Handler {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ChannelPerHour <= 0 {
		o.ChannelPerHour = config.DefaultAskDiscordChannelPerHour
	}
	watched := map[string]bool{}
	for _, id := range o.ChannelIDs {
		watched[id] = true
	}
	return &Handler{
		opts: o, watched: watched, logger: o.Logger, now: o.Now, sem: make(chan struct{}, maxInFlight),
		self: self, parents: map[string]string{}, answers: map[string]answerRef{}, channels: map[string]*channelWindow{},
	}
}

// OnEvent is the gateway callback. It never blocks: questions are answered
// on their own goroutine, bounded by maxInFlight.
func (h *Handler) OnEvent(ctx context.Context, ev discord.GatewayEvent) {
	switch ev.Type {
	case "READY":
		var r struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		if json.Unmarshal(ev.Data, &r) == nil && r.User.ID != "" {
			h.mu.Lock()
			h.self = r.User.ID
			h.mu.Unlock()
		}
	case "THREAD_CREATE":
		var th struct {
			ID       string `json:"id"`
			ParentID string `json:"parent_id"`
		}
		if json.Unmarshal(ev.Data, &th) == nil && th.ID != "" && th.ParentID != "" {
			h.rememberParent(th.ID, th.ParentID)
		}
	case "MESSAGE_CREATE":
		var m Message
		if json.Unmarshal(ev.Data, &m) != nil || !h.addressed(m) {
			return
		}
		select {
		case h.sem <- struct{}{}:
		default:
			h.logger.Warn("ask discord: busy, dropping a question")
			return
		}
		go func() {
			defer func() { <-h.sem }()
			h.HandleMessage(ctx, m)
		}()
	}
}

// addressed reports a message from a person that mentions this bot. Nothing
// else is read; Discord does not even deliver the text of other messages.
func (h *Handler) addressed(m Message) bool {
	h.mu.Lock()
	self := h.self
	h.mu.Unlock()
	if self == "" || m.Author.Bot || m.Author.ID == "" || m.Author.ID == self {
		return false
	}
	for _, u := range m.Mentions {
		if u.ID == self {
			return true
		}
	}
	return false
}

// HandleMessage answers one message. It is synchronous; OnEvent calls it on
// a goroutine.
func (h *Handler) HandleMessage(ctx context.Context, m Message) {
	if !h.addressed(m) || !h.isWatched(m.ChannelID) {
		return
	}
	// Every reply counts against the channel cap, so repeated bare mentions
	// cannot make the bot post without limit. Past the cap the channel is
	// told once per window, then the bot stays quiet until it resets.
	if wait, ok, tell := h.allowChannel(h.root(m.ChannelID)); !ok {
		if tell {
			h.reply(m, fmt.Sprintf(msgChannelBusy, int(wait.Minutes())+1))
		}
		return
	}
	question := CleanQuestion(m.Content)
	if !ReadsAsQuestion(question) {
		h.reply(m, Notice)
		return
	}
	valid, outcome := askai.ValidateQuestion(question)
	switch outcome {
	case askai.OutcomeRefusedSecretShape:
		// Refused before anything leaves the hive.
		h.logger.Info("audit: ask discord request", "outcome", string(outcome))
		h.reply(m, msgRefused)
		return
	case askai.OutcomeInvalidQuestion:
		h.reply(m, fmt.Sprintf(msgTooLong, askai.MaxQuestionRunes))
		return
	}
	asker := h.opts.Asker()
	if asker == nil {
		h.reply(m, msgUnavailable+askai.DocsHomeURL)
		return
	}
	person := askai.PersonKey(personKeyPrefix + m.Author.ID)
	req := askai.Request{Person: person, Question: valid, TriggerConsent: true}
	if m.MessageReference != nil {
		req.Conversation = h.conversation(m.MessageReference.MessageID, person)
	}
	res := asker.Ask(ctx, req)
	switch res.Outcome {
	case askai.OutcomeOK:
		id := h.reply(m, FormatAnswer(res))
		h.rememberAnswer(id, person, res.Conversation)
	case askai.OutcomeNoCitedAnswer:
		h.reply(m, res.Message+" "+msgEscalated)
		h.escalate(m)
	default:
		msg := res.Message
		if msg == "" {
			msg = msgUnavailable + askai.DocsHomeURL
		}
		h.reply(m, msg)
	}
}

// CleanQuestion drops mentions and collapses whitespace.
func CleanQuestion(content string) string {
	return strings.Join(strings.Fields(mentionPattern.ReplaceAllString(content, " ")), " ")
}

// ReadsAsQuestion is the intake filter: at least minQuestionWords words and a
// letter. A bare mention or "hi" gets the notice instead.
func ReadsAsQuestion(q string) bool {
	if len(strings.Fields(q)) < minQuestionWords {
		return false
	}
	return strings.IndexFunc(q, unicode.IsLetter) >= 0
}

// FormatAnswer lays out an answer with its sources and the AI label, within
// Discord's message cap. Source links are wrapped in <> so Discord shows no
// previews.
func FormatAnswer(r askai.Result) string {
	var tail strings.Builder
	if r.Uncertain {
		tail.WriteString("\n\n" + msgUncertain)
	}
	if len(r.Sources) > 0 {
		tail.WriteString("\n\n**Sources**")
		for _, s := range r.Sources {
			title := strings.TrimSpace(s.Title)
			if title == "" {
				title = s.URL
			}
			tail.WriteString("\n- " + title + ": <" + s.URL + ">")
		}
	}
	tail.WriteString("\n" + AILabel)
	room := messageLimit - utf8.RuneCountInString(tail.String())
	if room < 2 {
		room = 2
	}
	answer := strings.TrimSpace(r.Answer)
	if utf8.RuneCountInString(answer) > room {
		answer = string([]rune(answer)[:room-1]) + "…"
	}
	return answer + tail.String()
}

func (h *Handler) reply(m Message, content string) string {
	id, err := h.opts.Discord.ReplyTo(m.ChannelID, m.ID, content)
	if err != nil {
		h.logger.Warn("ask discord: reply failed", "error", err)
	}
	return id
}

// escalate marks an unanswered question and, when configured, links it in
// the maintainers' channel. The link points at the message; its text is not
// copied.
func (h *Handler) escalate(m Message) {
	if err := h.opts.Discord.AddReaction(m.ChannelID, m.ID, escalationEmoji); err != nil {
		h.logger.Warn("ask discord: escalation reaction failed", "error", err)
	}
	if h.opts.EscalationChannelID == "" || m.GuildID == "" {
		return
	}
	link := "https://discord.com/channels/" + m.GuildID + "/" + m.ChannelID + "/" + m.ID
	if err := h.opts.Discord.SendMessageTo(h.opts.EscalationChannelID, "Ask Hive found no cited answer in the docs for "+link); err != nil {
		h.logger.Warn("ask discord: escalation post failed", "error", err)
	}
}

// isWatched reports a watched channel, or a thread (forum post) in one.
func (h *Handler) isWatched(channelID string) bool {
	return h.watched[h.root(channelID)]
}

// root is the watched channel a message counts against: the channel itself,
// or the parent of a thread.
func (h *Handler) root(channelID string) string {
	if h.watched[channelID] {
		return channelID
	}
	h.mu.Lock()
	parent, ok := h.parents[channelID]
	h.mu.Unlock()
	if ok {
		return parent
	}
	parent, err := h.opts.Discord.ChannelRoot(channelID)
	if err != nil {
		h.logger.Warn("ask discord: channel lookup failed", "error", err)
		return channelID
	}
	h.rememberParent(channelID, parent)
	return parent
}

func (h *Handler) rememberParent(channelID, parent string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.parents) >= maxTracked {
		h.parents = map[string]string{}
	}
	h.parents[channelID] = parent
}

// allowChannel is the per-channel hourly cap; a thread counts against its
// watched parent. When the cap is reached, tell is true only for the first
// refusal in the window.
func (h *Handler) allowChannel(root string) (wait time.Duration, ok, tell bool) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	w := h.channels[root]
	if w == nil {
		w = &channelWindow{}
		h.channels[root] = w
	}
	if w.start.IsZero() || !now.Before(w.start.Add(time.Hour)) {
		w.start, w.count, w.toldBusy = now, 0, false
	}
	if w.count >= h.opts.ChannelPerHour {
		tell = !w.toldBusy
		w.toldBusy = true
		return w.start.Add(time.Hour).Sub(now), false, tell
	}
	w.count++
	return 0, true, false
}

// rememberAnswer maps the bot's answer message to the opaque conversation
// handle, so a reply to it follows up in the same thread.
func (h *Handler) rememberAnswer(messageID, person, conversation string) {
	if messageID == "" || conversation == "" {
		return
	}
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.answers) >= maxTracked {
		for k, a := range h.answers {
			if !now.Before(a.expires) {
				delete(h.answers, k)
			}
		}
		if len(h.answers) >= maxTracked {
			h.answers = map[string]answerRef{}
		}
	}
	h.answers[messageID] = answerRef{person: person, conversation: conversation, expires: now.Add(askai.DefaultConversationTTL)}
}

// conversation is the handle for a reply to one of the bot's answers, only
// for the person who asked it; anyone else starts a new conversation.
func (h *Handler) conversation(messageID, person string) string {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	a, ok := h.answers[messageID]
	if !ok || a.person != person || !now.Before(a.expires) {
		return ""
	}
	return a.conversation
}
