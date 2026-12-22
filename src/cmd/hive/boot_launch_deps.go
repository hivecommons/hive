package main

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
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

// spawnNamedLoop is the production bootLaunchDeps.spawn (hivecommons/hive#26055):
// every background loop the daemon starts at boot goes through here, so the
// loop's name reaches the logs and a panic inside it leaves a structured
// trace before the process dies. The name the caller hands spawn was
// previously discarded (`go fn()`), which made a panicking loop
// indistinguishable from any other crash in the raw runtime dump.
func spawnNamedLoop(logger *slog.Logger) func(name string, fn func()) {
	return func(name string, fn func()) {
		go runNamedLoop(logger, name, fn)
	}
}

// runNamedLoop is the shared body of the daemon's named background loops:
// spawnNamedLoop starts it for the boot-time loops, and the long-lived loops
// started elsewhere (sweep workers, sentinel/clanker event queues, agent
// status relay, matrix ingest, crux supervision) start it directly with
// `go runNamedLoop(...)`. It announces the loop by name, then runs fn; if fn
// panics, it recovers just long enough to log the loop name, the panic value
// and the stack through the daemon's slog pipeline, then re-panics.
//
// The process-death policy is deliberately UNCHANGED (#26055): a panic in a
// background loop still kills the daemon, because the daemon runs supervised
// (systemd / kubelet) and a restart is the only sound recovery from a panic —
// it may have interrupted a mutation mid-flight. What changes is that the
// death is now attributed: hive.log carries the structured error naming the
// loop instead of only the unstructured runtime dump on stderr. The recover
// must stay in this function's deferred closure for recover() to see the
// panic; tests call runNamedLoop synchronously to observe the re-panic.
func runNamedLoop(logger *slog.Logger, name string, fn func()) {
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("background loop started", "loop", name)
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		logger.Error("background loop panicked; re-panicking to keep fail-fast process death",
			"loop", name,
			"panic", fmt.Sprint(r),
			"stack", string(debug.Stack()))
		panic(r)
	}()
	fn()
}

func defaultBootLaunchDeps(logger *slog.Logger) bootLaunchDeps {
	return bootLaunchDeps{
		spawn: spawnNamedLoop(logger),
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
