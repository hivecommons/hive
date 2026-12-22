package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/chat"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/dashchat"
	"github.com/hivecommons/hive/pkg/discord"
)

// agentLaunchStagger is the pause between consecutive agent launches at
// startup so a fleet of agents does not all hit the model gateway at once.
const agentLaunchStagger = 15 * time.Second

// chatPersonaStorePath is the persona store every chat transport shares, on
// the /data PVC so `!persona` records survive a restart (hivecommons/hive#9175).
const chatPersonaStorePath = "/data/chat-personas.json"

// bootLaunchDeps are bootLaunch's effects (#7571, step 2): the goroutines
// (dashboard serve, staggered launch loop), the Discord bot, the chat persona
// store, the stagger wait, the per-agent process start, and the pack
// on-demand lookup. The launch loop body itself runs for real so a test can
// drive it synchronously through spawn.
type bootLaunchDeps struct {
	spawn            func(name string, fn func())
	startDashChat    func(ctx context.Context, cfg dashchat.Config, agentNames []string, logger *slog.Logger) (*dashchat.Bot, error)
	startDiscordBot  func(ctx context.Context, cfg discord.Config, agentNames []string, logger *slog.Logger) (func(string) error, error)
	openPersonaStore func() (*chat.FilePersonaStore, error)
	onDemandFromPack func() map[string]bool
	// waitStagger blocks for the launch stagger; it returns false when ctx
	// ended first so the loop aborts instead of launching into a shutdown.
	waitStagger func(ctx context.Context) bool
	startAgent  func(ctx context.Context, mgr crux.Runtime, name string) error
	serve       func(srv *dashboard.Server) error
}

// defaultBootLaunchDeps takes the daemon's logger so the spawn it installs can
// attribute the loops it starts (#26055): the loop's name is logged at spawn
// time, and a panic in the loop is logged with that name, the panic value and
// the stack before the process dies as it always did.
func defaultBootLaunchDeps(logger *slog.Logger) bootLaunchDeps {
	return bootLaunchDeps{
		spawn: func(name string, fn func()) { go runBackgroundLoop(logger, name, fn) },
		startDashChat: func(ctx context.Context, cfg dashchat.Config, agentNames []string, logger *slog.Logger) (*dashchat.Bot, error) {
			bot := dashchat.NewBot(cfg, logger)
			bot.SetAgentNames(agentNames)
			return bot, bot.Start(ctx)
		},
		startDiscordBot: func(ctx context.Context, cfg discord.Config, agentNames []string, logger *slog.Logger) (func(string) error, error) {
			bot := discord.NewBot(cfg, logger)
			bot.SetAgentNames(agentNames)
			return bot.SendMessage, bot.Start(ctx)
		},
		openPersonaStore: func() (*chat.FilePersonaStore, error) { return chat.OpenFilePersonaStore(chatPersonaStorePath) },
		onDemandFromPack: config.OnDemandAgentsFromPacks,
		waitStagger: func(ctx context.Context) bool {
			select {
			case <-time.After(agentLaunchStagger):
				return true
			case <-ctx.Done():
				return false
			}
		},
		startAgent: func(ctx context.Context, mgr crux.Runtime, name string) error { return mgr.Start(ctx, name) },
		// Gateway pricing is process-wide (tokens.SetGatewayPricer), so the
		// production boot installs it, not Server.Start, which tests call.
		serve: func(s *dashboard.Server) error {
			s.InstallGatewayPricer()
			return s.Start()
		},
	}
}
