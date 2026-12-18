// Package intakediscord is the Discord transport of the hive's inbound
// issue intake (hivecommons/hive#25186): an operator types an idea into a
// bound channel and the transport-agnostic core (pkg/issueintake) files it
// as a GitHub issue. It reuses the gateway client the Ask front-end runs on
// (pkg/discord) and its unprivileged intents: by default only messages that
// mention the bot carry text, which is exactly the intake trigger. A
// channel bound with all_messages files every operator message, which needs
// the Message Content intent the application owner toggles in the Discord
// developer portal. Design: src/docs/issue-intake.md.
package intakediscord

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/issueintake"
)

const (
	// threadNameLimit is Discord's cap on a thread name.
	threadNameLimit = 100
	// maxInFlight bounds concurrent filings; more are dropped and logged.
	maxInFlight = 4
	// discordEpochMs is Discord's epoch in milliseconds; a snowflake id
	// carries (unixMs - discordEpochMs) << snowflakeShift.
	discordEpochMs = 1420070400000
	// snowflakeShift is how many bits a snowflake id shifts the timestamp
	// by.
	snowflakeShift = 22
)

// mentionPattern matches user, role and channel mentions; they are ids of
// people and places, never part of an issue.
var mentionPattern = regexp.MustCompile(`<(?:@[!&]?|#)[0-9]+>`)

// Discord is the slice of the REST API the transport uses (*discord.Bot).
type Discord interface {
	ReplyTo(channelID, messageID, content string) (string, error)
	SendMessageTo(channelID, content string) error
	StartThreadFromMessage(channelID, messageID, name string) (string, error)
	SelfID() (string, error)
}

// Filer is the intake core's GitHub writer.
type Filer = issueintake.Filer

// Message is the part of a Discord MESSAGE_CREATE the transport reads.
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
}

// Options configure a Handler.
type Options struct {
	Discord Discord
	// File is the intake core's filing path.
	File func(ctx context.Context, m issueintake.Message) issueintake.Result
	// Bindings maps each watched channel to its mode: AllMessages files
	// every operator message, else only messages that mention the bot.
	Bindings map[string]issueintake.Binding
	Logger   *slog.Logger
	Now      func() time.Time
}

// Handler turns bound-channel messages into intake filings.
type Handler struct {
	opts    Options
	watched map[string]issueintake.Binding
	logger  *slog.Logger
	now     func() time.Time
	sem     chan struct{}
	mu      sync.Mutex
	self    string
}

// NewHandler builds a handler. self is the bot's user id; READY sets it too.
func NewHandler(o Options, self string) *Handler {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	watched := make(map[string]issueintake.Binding, len(o.Bindings))
	for id, b := range o.Bindings {
		watched[id] = b
	}
	return &Handler{
		opts: o, watched: watched, logger: o.Logger, now: o.Now,
		sem: make(chan struct{}, maxInFlight), self: self,
	}
}

// OnEvent is the gateway callback. It never blocks: messages are filed on
// their own goroutine, bounded by maxInFlight.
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
	case "MESSAGE_CREATE":
		var m Message
		if json.Unmarshal(ev.Data, &m) != nil {
			return
		}
		select {
		case h.sem <- struct{}{}:
		default:
			h.logger.Warn("intake discord: busy, dropping a message", "message", m.ID)
			return
		}
		go func() {
			defer func() { <-h.sem }()
			h.HandleMessage(ctx, m)
		}()
	}
}

// HandleMessage files one message. It is synchronous; OnEvent calls it on a
// goroutine.
func (h *Handler) HandleMessage(ctx context.Context, m Message) {
	if h.opts.File == nil || !h.readable(m) {
		return
	}
	binding, watched := h.watched[m.ChannelID]
	if !watched {
		return
	}
	self := h.selfID()
	triggered := binding.AllMessages || mentions(m, self)
	if !triggered {
		return
	}
	text := CleanText(m.Content)
	at := h.now().UTC()
	if ts, err := discordSnowflakeTime(m.ID); err == nil {
		at = ts
	}
	res := h.opts.File(ctx, issueintake.Message{
		Transport: issueintake.DiscordTransport,
		SenderID:  m.Author.ID,
		ChannelID: m.ChannelID,
		MessageID: m.ID,
		Text:      text,
		At:        at,
		Link:      messageLink(m),
	})
	if res.Reply == "" {
		// A non-operator sender: the core logged the refusal; the channel
		// stays quiet so the sender learns nothing about the intake.
		return
	}
	h.announce(m, text, res)
}

// readable reports a message the transport may read at all: from a person
// that is not the bot itself. The operator allowlist is enforced by the
// core, fail closed.
func (h *Handler) readable(m Message) bool {
	if m.Author.Bot || m.Author.ID == "" || m.Author.ID == h.selfID() {
		return false
	}
	return true
}

func (h *Handler) selfID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.self
}

// mentions reports a message addressed to the bot: Discord lists the user in
// the mentions array, and the content carries the <@id> (or <@!id>) token,
// so either is accepted.
func mentions(m Message, self string) bool {
	if self == "" {
		return false
	}
	for _, u := range m.Mentions {
		if u.ID == self {
			return true
		}
	}
	return strings.Contains(m.Content, "<@"+self+">") || strings.Contains(m.Content, "<@!"+self+">")
}

// CleanText drops mentions and mention-shaped noise and trims.
func CleanText(content string) string {
	return strings.TrimSpace(mentionPattern.ReplaceAllString(content, " "))
}

// messageLink is the message's permalink; empty without a guild id.
func messageLink(m Message) string {
	if m.GuildID == "" || m.ChannelID == "" || m.ID == "" {
		return ""
	}
	return fmt.Sprintf("https://discord.com/channels/%s/%s/%s", m.GuildID, m.ChannelID, m.ID)
}

// announce delivers the filing result where the owner typed: a thread
// started from the message carries the issue link, and a failure to start
// one falls back to a plain reply.
func (h *Handler) announce(m Message, text string, res issueintake.Result) {
	name := threadName(text)
	if name != "" {
		if threadID, err := h.opts.Discord.StartThreadFromMessage(m.ChannelID, m.ID, name); err == nil {
			if err := h.opts.Discord.SendMessageTo(threadID, res.Reply); err != nil {
				h.logger.Warn("intake discord: thread reply failed", "error", err, "message", m.ID)
			}
			return
		} else {
			h.logger.Warn("intake discord: thread start failed, replying in channel", "error", err, "message", m.ID)
		}
	}
	if _, err := h.opts.Discord.ReplyTo(m.ChannelID, m.ID, res.Reply); err != nil {
		h.logger.Warn("intake discord: reply failed", "error", err, "message", m.ID)
	}
}

// threadName names the filing thread after the idea's first line.
func threadName(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	first = strings.TrimSpace(first)
	if first == "" {
		return "Issue intake"
	}
	if utf8.RuneCountInString(first) <= threadNameLimit {
		return first
	}
	return string([]rune(first)[:threadNameLimit])
}

// discordSnowflakeTime decodes a Discord snowflake's timestamp: the message
// id carries when it was sent, which is the provenance timestamp even when
// the hive processes it later.
func discordSnowflakeTime(id string) (time.Time, error) {
	v, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
	if err != nil || v <= 0 {
		return time.Time{}, fmt.Errorf("not a snowflake: %q", id)
	}
	return time.UnixMilli((v >> snowflakeShift) + discordEpochMs).UTC(), nil
}
