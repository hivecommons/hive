package discord

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/ioscan"
)

// InboundMessage is one human-authored Discord message handed to an issue
// intake handler (hivecommons/hive#25186). It is the transport's own shape so
// pkg/discord stays free of the intake and GitHub packages.
type InboundMessage struct {
	ChannelID  string
	MessageID  string
	AuthorID   string
	AuthorName string
	Text       string
	SentAt     time.Time
}

// IntakeHandler decides what to do with an inbound message and returns the
// reply to post in a thread under it, or "" to stay silent (non-operators get
// no reaction at all, so an unauthorised poster cannot probe the bot).
type IntakeHandler func(ctx context.Context, msg InboundMessage) string

// intakeThreadNameLimit keeps the thread title short; Discord caps it at
// threadNameLimit and the issue title is long enough on its own.
const intakeThreadNameLimit = 60

// ListenIssueIntake polls every channel in channelIDs until ctx is done and
// hands each new non-bot message to handle. A non-empty reply is posted in a
// thread started from the message (falling back to the channel when the
// thread cannot be created) so the result stays attached to the request.
func (b *Bot) ListenIssueIntake(ctx context.Context, channelIDs []string, handle IntakeHandler) {
	if handle == nil {
		return
	}
	var wg sync.WaitGroup
	for _, raw := range channelIDs {
		channelID := strings.TrimSpace(raw)
		if channelID == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.pollLoop(ctx, channelID, func(msg discordMessage) {
				b.handleIntakeMessage(ctx, channelID, msg, handle)
			})
		}()
	}
	wg.Wait()
}

func (b *Bot) handleIntakeMessage(ctx context.Context, channelID string, msg discordMessage, handle IntakeHandler) {
	if msg.Author.Bot || msg.Author.ID == "" {
		return
	}
	text, _ := ioscan.EnforceInput(msg.Content)
	sentAt, _ := time.Parse(time.RFC3339Nano, msg.Timestamp)
	reply := handle(ctx, InboundMessage{
		ChannelID:  channelID,
		MessageID:  msg.ID,
		AuthorID:   msg.Author.ID,
		AuthorName: msg.Author.Username,
		Text:       text,
		SentAt:     sentAt,
	})
	if strings.TrimSpace(reply) == "" {
		return
	}
	target := channelID
	threadName := intakeThreadName(text)
	if threadID, err := b.StartThreadFromMessage(channelID, msg.ID, threadName); err != nil {
		b.logger.Warn("discord issue intake: thread failed, replying in channel", "channel_id", channelID, "message_id", msg.ID, "error", err)
	} else {
		target = threadID
	}
	if err := b.SendMessageTo(target, reply); err != nil {
		b.logger.Warn("discord issue intake: reply failed", "channel_id", channelID, "message_id", msg.ID, "error", err)
	}
}

// intakeThreadName is the first non-blank line of the request, trimmed to a
// thread-title length; a blank request gets a fixed name.
func intakeThreadName(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return truncateRunes(line, intakeThreadNameLimit)
		}
	}
	return "issue intake"
}
