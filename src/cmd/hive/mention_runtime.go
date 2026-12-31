package main

import (
	"context"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/mention"
)

func (b *boot) ensureMentionStore() *mention.Store {
	if b.mentionStore != nil {
		return b.mentionStore
	}
	store, err := mention.NewStore("/data/github-mention-triggers.json")
	if err != nil {
		b.logger.Error("mention trigger store unavailable; GitHub mentions disabled and Actions OIDC dispatch will refuse", "error", err)
		return nil
	}
	b.mentionStore = store
	return store
}

func (b *boot) syncMentionRuntime() {
	if b == nil || b.cfg == nil {
		return
	}
	enabled := b.ghClient != nil && b.cfg.GitHub.HasUsableApp() && b.cfg.GitHub.Mentions.Enabled
	if !enabled {
		b.stopMentionPoller()
		return
	}
	if b.mentionPollerCancel != nil {
		return
	}
	store := b.ensureMentionStore()
	if store == nil {
		return
	}
	handler := mention.NewHandler(mention.Options{
		ConfigFunc:     func() config.GitHubMentionsConfig { return b.cfg.GitHub.Mentions },
		ActionsFunc:    func() config.GitHubActionsConfig { return b.cfg.GitHub.Actions },
		ReviewBotsFunc: func() config.ReviewBotsConfig { return b.cfg.Classification.ReviewBots },
		Roles: func(login string) (string, bool) {
			return b.cfg.Dashboard.AuthorizedRole(login)
		},
		Repos: func() []string {
			if b.ghClient == nil {
				return nil
			}
			return b.ghClient.ActiveRepositories()
		},
		RepoOwner:  func() string { return b.cfg.Project.Org },
		Agents:     b.mentionAgents,
		GitHubFunc: func() mention.GitHub { return b.ghClient },
		Store:      store,
		Kick: func(agentName, message, source string) error {
			// No span covers mention handling yet, so this is a root span
			// today; routing through the context-aware call keeps the
			// delivery leg ready to join one (hivecommons/hive#28931).
			return sendKickWithTraceContext(b.kickTraceContext(), b.agentMgr, agentName, message, source)
		},
		Audit: func(action, detail, agentName string) {
			b.dashSrv.AuditLog("system", action, detail, agentName)
			recordLifecycleFromAudit(b.dashSrv, b.cfg.Project.Org, github.AuditRecord{Action: action, Detail: detail, Agent: agentName})
		},
	})
	poller := mention.NewPoller(nil, func() []string {
		if b.ghClient == nil {
			return nil
		}
		return b.ghClient.ActiveRepositories()
	}, store, handler, b.cfg.GitHub.Mentions.PollIntervalEffective(), b.logger)
	poller.SetGitHubGetter(func() mention.GitHub { return b.ghClient })
	poller.SetEnabledFunc(func() bool {
		return b.cfg.GitHub.Mentions.Enabled
	})
	// One receiver serves both the standalone mention webhook (when
	// webhook_enabled) and verified deliveries to the main GitHub App webhook
	// (hivecommons/hive#21459), so they share one per-repo min-gap.
	var receiver *mention.WebhookReceiver
	if b.cfg.GitHub.Mentions.WebhookEnabled {
		receiver = mention.NewWebhookReceiver(func() string {
			return b.cfg.GitHub.Mentions.WebhookSecretEffective()
		}, poller, b.cfg.GitHub.Mentions.WebhookMinGapEffective(), b.logger)
		b.mentionWebhook = receiver
	} else {
		receiver = mention.NewVerifiedEventReceiver(poller, b.cfg.GitHub.Mentions.WebhookMinGapEffective(), b.logger)
	}
	receiver.SetReposFunc(func() []string {
		if b.ghClient == nil {
			return nil
		}
		return b.ghClient.ActiveRepositories()
	})
	receiver.SetRepoOwnerFunc(func() string { return b.cfg.Project.Org })
	b.mentionEvents.Store(receiver)
	ctx, cancel := context.WithCancel(b.ctx)
	b.mentionPollerCancel = cancel
	go poller.Run(ctx)
	responder := mention.NewResponder(store, func() mention.GitHub { return b.ghClient }, b.mentionAgents, b.cfg.GitHub.Mentions.PerThreadMaxEffective(), b.logger)
	responder.SetPerThreadMaxFunc(func() int {
		return b.cfg.GitHub.Mentions.PerThreadMaxEffective()
	})
	// Fan-out, beside the Linear agent's observer (hivecommons/hive#7483).
	crux.AddLegacyKickObserver(b.agentMgr, responder.HandleAgentEvent)
	b.logger.Info("GitHub mention trigger poller started", "interval", b.cfg.GitHub.Mentions.PollIntervalEffective())
}

// mentionEventFunc is the dashboard.Dependencies.MentionEvent hook: hand a
// verified main-webhook delivery to the mention pipeline while
// github.mentions.enabled is on. The receiver is resolved per delivery
// because it is built after the dashboard dependencies are wired.
func (b *boot) mentionEventFunc() func(event string, body []byte) bool {
	return func(event string, body []byte) bool {
		if b == nil || b.cfg == nil || !b.cfg.GitHub.Mentions.Enabled {
			return false
		}
		receiver := b.mentionEvents.Load()
		if receiver == nil {
			return false
		}
		return receiver.HandleVerifiedEvent(event, body)
	}
}

func (b *boot) stopMentionPoller() {
	if b == nil || b.mentionPollerCancel == nil {
		return
	}
	b.mentionPollerCancel()
	b.mentionPollerCancel = nil
	b.logger.Info("GitHub mention trigger poller stopped")
}

func (b *boot) mentionAgents() []mention.AgentInfo {
	out := make([]mention.AgentInfo, 0, len(b.cfg.Agents))
	for name, ac := range b.cfg.Agents {
		out = append(out, mention.AgentInfo{
			Name:         name,
			Enabled:      ac.Enabled,
			Converse:     ac.Converse != nil && *ac.Converse,
			Mention:      ac.HasEnabledChannel(config.ChannelTypeMention),
			GovernorKick: ac.UsesGovernorKick(),
		})
	}
	return out
}
