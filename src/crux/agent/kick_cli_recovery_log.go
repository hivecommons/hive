package agent

// logCLIRestartBeforeKick records the restart a kick delivery performs when it
// finds the CLI crashed (bare shell) or parked on a consent screen (SendKick,
// deliverKickAsync). The line feeds the agent_cli_restart_loop self-report;
// with only name/consent_screen it could not say why the CLI kept dying
// (#22238), so it also carries the backend and a bounded tail of the pane the
// check just captured — the shell error or crash message the restart is about
// to destroy. The slog feed scrubs and bounds it before storage.
//
// Callers reach this after releasing m.mu, so they resolve backend with
// effectiveBackend while still holding the lock: BackendOverride is written
// under m.mu (SetBackendOverride) and must not be read here.
func (m *Manager) logCLIRestartBeforeKick(name, backend, pane string, consentScreen bool) {
	m.logger.Warn("agent CLI crashed or stuck on consent screen, restarting before kick",
		"name", name, "consent_screen", consentScreen,
		"backend", backend,
		"pane_tail", truncateTail(paneTail(pane, startupKickDropPaneTailLines), startupKickDropPaneTailRunes))
}
