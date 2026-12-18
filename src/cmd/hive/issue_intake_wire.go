package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/hivecommons/hive/pkg/chat"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intake"
)

// liveIssueCreator files through whatever GitHub client the hive currently
// holds, so an App credential rebuild after boot is followed (#9621).
type liveIssueCreator struct{ b *boot }

func (l liveIssueCreator) CreateIssue(ctx context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error) {
	client := l.b.currentGitHubClient()
	if client == nil {
		return github.CreateIssueResult{}, fmt.Errorf("github client not configured")
	}
	return client.CreateIssue(ctx, req) // writeback:solicited operator-triggered issue intake (hivecommons/hive#25186); the ratchet-counted call is intake.GitHubFiler
}

// newIssueIntakeService builds the intake core from
// notifications.discord.issue_intake. It returns nil when no channel is
// bound, which is the default: intake is opt-in per channel.
func newIssueIntakeService(cfg *config.Config, filer intake.Filer, logger *slog.Logger) (*intake.Service, error) {
	resolved, err := cfg.IssueIntakeBindings()
	if err != nil {
		return nil, err
	}
	if len(resolved) == 0 {
		return nil, nil
	}
	bindings := make(map[string]intake.Binding, len(resolved))
	for channel, r := range resolved {
		bindings[channel] = intake.Binding{Repo: r.Repo, Labels: r.Labels}
	}
	allowed := cfg.Notifications.Discord.AllowedUsers
	return intake.NewService(intake.Config{
		Bindings:  bindings,
		Authorize: func(senderID string) bool { return chat.IsOwner(allowed, senderID) },
		Filer:     filer,
		Logger:    logger,
	})
}

// discordIntakeHandler adapts a Discord inbound message to the intake core
// and turns its result into the thread reply (empty for silence).
func discordIntakeHandler(svc *intake.Service) discord.IntakeHandler {
	return func(ctx context.Context, msg discord.InboundMessage) string {
		return svc.Handle(ctx, intake.Message{
			Transport:  "discord",
			ChannelID:  msg.ChannelID,
			ID:         msg.MessageID,
			SenderID:   msg.AuthorID,
			SenderName: msg.AuthorName,
			Timestamp:  msg.SentAt,
			Text:       msg.Text,
		}).Reply
	}
}

// startNotificationsIssueIntake wires the Discord issue intake watcher when at least one
// channel is bound and a bot token is configured. It runs its own bot
// instance: the chat bot is bound to a single channel and intake channels
// are separate by design, so neither loop sees the other's messages.
func (b *boot) startNotificationsIssueIntake(deps bootLaunchDeps) {
	dc := b.cfg.Notifications.Discord
	if dc == nil || len(dc.IssueIntake) == 0 {
		return
	}
	if dc.BotToken == "" {
		b.logger.Warn("discord issue intake configured but notifications.discord.bot_token is empty; intake disabled")
		return
	}
	svc, err := newIssueIntakeService(b.cfg, intake.GitHubFiler{Client: liveIssueCreator{b: b}}, b.logger)
	if err != nil {
		b.logger.Warn("discord issue intake disabled", "error", err)
		return
	}
	if svc == nil {
		return
	}
	bot := discord.NewBot(discord.Config{Token: dc.BotToken}, b.logger)
	channels := svc.Channels()
	deps.spawn("discord-issue-intake", func() {
		bot.ListenIssueIntake(b.ctx, channels, discordIntakeHandler(svc))
	})
	b.logger.Info("discord issue intake started", "channels", channels)
}
