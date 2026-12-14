package pushbroker

// WorkspaceReadEnv is the environment for a read-only git command the host
// runs in a workspace a sandboxed agent wrote, such as the `git status` a
// failed kick records. It is the observation environment: credentials and
// inherited GIT_* variables are stripped, system and global configuration are
// ignored, and the command-scope overrides route hooks to /dev/null and turn
// core.fsmonitor off, so an fsmonitor the agent planted never runs as the
// hive's UID. root is the workspace's canonical path, the only safe.directory.
func WorkspaceReadEnv(env []string, root string) []string {
	return workspaceObservationEnv(env, root)
}

// WorkspaceConfigHostile reports whether `git config --list -z --show-scope`
// output from a workspace holds a repository-scoped key outside the broker's
// allowlist (filter.*.clean, include.path, core.fsmonitor, ...). Such a
// workspace must not have git run in it at all: a clean filter in particular
// has no command-scope override.
func WorkspaceConfigHostile(config []byte) bool {
	return len(workspaceConfigOffenders(config, DefaultRemote, nil)) != 0
}
