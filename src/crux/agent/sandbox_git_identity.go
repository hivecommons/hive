package agent

// sandboxGitIdentityEnv pins the sandbox's commit identity to the lane, the
// same way the in-pane launch does (manager_env.go, #9478). Without it the
// sandbox image has no hive /etc/gitconfig and the model improvises an
// identity ("hive-quality@users.noreply.github.com"), which the
// signed-commit reconciler then classifies as a person's work and refuses to
// re-author (#21145). GIT_AUTHOR_*/GIT_COMMITTER_* beat every config layer,
// and SanitizedEnv passes explicit entries through without the allowlist, so
// the identity holds however the sandbox's git is configured. Empty when the
// identity is unavailable: the kick then runs as it did before.
func sandboxGitIdentityEnv(spec SandboxKickSpec) map[string]string {
	botUserID := int64(0)
	if spec.appBotUserID != nil {
		botUserID = spec.appBotUserID()
	}
	name, email, ok := agentGitIdentity(spec.Agent, botUserID, spec.appBotLogin)
	if !ok {
		return nil
	}
	return map[string]string{
		"GIT_AUTHOR_NAME":     name,
		"GIT_AUTHOR_EMAIL":    email,
		"GIT_COMMITTER_NAME":  name,
		"GIT_COMMITTER_EMAIL": email,
	}
}
