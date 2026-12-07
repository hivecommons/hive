package agent

// logCLIRestartBeforeKick records the restart a kick delivery performs when it
// finds the CLI crashed (bare shell) or parked on a consent screen (SendKick,
// deliverKickAsync). The line feeds the agent_cli_restart_loop self-report;
// with only name/consent_screen it could not say why the CLI kept dying
// (#22238), so it also carries the backend and a bounded tail of the pane the
// check just captured — the shell error or crash message the restart is about
// to destroy. The slog feed scrubs and bounds it before storage.
func (m *Manager) logCLIRestartBeforeKick(agent *AgentProcess, pane string, consentScreen bool) {
	m.logger.Warn("agent CLI crashed or stuck on consent screen, restarting before kick",
		"name", agent.Name, "consent_screen", consentScreen,
		"backend", effectiveBackend(agent),
		"pane_tail", truncateTail(paneTail(pane, startupKickDropPaneTailLines), startupKickDropPaneTailRunes))
}
