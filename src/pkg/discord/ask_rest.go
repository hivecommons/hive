package discord

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// REST calls the Ask front-end (pkg/askdiscord, #22099) needs beyond posting.
// Like every other call they go through do, so they share the 429 handling
// and the outbound prose rule, and no message they post can ping anyone
// except, for a reply, the person replied to.

// threadChannelTypes are Discord's thread channel types (announcement,
// public and private thread).
var threadChannelTypes = map[int]bool{10: true, 11: true, 12: true}

// ReplyTo posts content as a reply to messageID in channelID and returns the
// new message's ID. It pings only the author of the message replied to.
func (b *Bot) ReplyTo(channelID, messageID, content string) (string, error) {
	if strings.TrimSpace(channelID) == "" || strings.TrimSpace(messageID) == "" {
		return "", fmt.Errorf("discord reply: channel id and message id are required")
	}
	payload := map[string]any{
		"content":           content,
		"allowed_mentions":  map[string]any{"parse": []string{}, "replied_user": true},
		"message_reference": map[string]any{"message_id": messageID, "fail_if_not_exists": false},
	}
	var msg struct {
		ID string `json:"id"`
	}
	if err := b.do(http.MethodPost, fmt.Sprintf("%s/channels/%s/messages", discordAPIBase, channelID), payload, &msg); err != nil {
		return "", err
	}
	return msg.ID, nil
}

// AddReaction adds the bot's reaction emoji (a Unicode emoji) to a message.
func (b *Bot) AddReaction(channelID, messageID, emoji string) error {
	if strings.TrimSpace(channelID) == "" || strings.TrimSpace(messageID) == "" || emoji == "" {
		return fmt.Errorf("discord reaction: channel id, message id and emoji are required")
	}
	u := fmt.Sprintf("%s/channels/%s/messages/%s/reactions/%s/@me", discordAPIBase, channelID, messageID, url.PathEscape(emoji))
	return b.do(http.MethodPut, u, nil, nil)
}

// PinMessage pins a message; the bot needs the Manage Messages (or Pin
// Messages) permission in the channel.
func (b *Bot) PinMessage(channelID, messageID string) error {
	if strings.TrimSpace(channelID) == "" || strings.TrimSpace(messageID) == "" {
		return fmt.Errorf("discord pin: channel id and message id are required")
	}
	return b.do(http.MethodPut, fmt.Sprintf("%s/channels/%s/pins/%s", discordAPIBase, channelID, messageID), nil, nil)
}

// ChannelRoot returns the channel a message in channelID belongs to for
// watching purposes: the parent of a thread (a forum post is a thread of its
// forum), else channelID itself.
func (b *Bot) ChannelRoot(channelID string) (string, error) {
	if strings.TrimSpace(channelID) == "" {
		return "", fmt.Errorf("discord channel: channel id is required")
	}
	var ch struct {
		Type     int    `json:"type"`
		ParentID string `json:"parent_id"`
		GuildID  string `json:"guild_id"`
	}
	if err := b.do(http.MethodGet, fmt.Sprintf("%s/channels/%s", discordAPIBase, channelID), nil, &ch); err != nil {
		return "", err
	}
	if threadChannelTypes[ch.Type] && ch.ParentID != "" {
		b.rememberGuild(channelID, ch.GuildID)
		return ch.ParentID, nil
	}
	return channelID, nil
}

// SelfID is the bot's own user ID.
func (b *Bot) SelfID() (string, error) {
	return b.selfID()
}
