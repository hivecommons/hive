package agent

// Claude Code commit and PR attribution (hivecommons/hive#20620).
//
// By default Claude Code appends `Co-Authored-By: Claude <model>
// <noreply@anthropic.com>` to every commit it makes and a "Generated with
// Claude Code" line to every PR body it writes. Hive agents commit and open
// PRs through the CLI, so every claude-backend agent's commits carried the
// trailer and the squash landed it on the default branch (seen on #20590).
// The owner does not accept AI tool attribution in anything hive or its
// agents write, so hive turns it off in every Claude settings file it seeds:
// the shared userSettings file interactive agents read
// (ensureClaudeRemoteControlDefault) and both inference-agent files
// (seedClaudeSettingsFiles). A sandbox Job seeds no settings file, so its
// claude command line carries the same keys as --settings JSON
// (claudeAttributionSettingsJSON, sandboxCommand).
//
// Two keys, because the CLI fleet spans versions:
//   - "attribution" {"commit": "", "pr": ""} is the current setting; an empty
//     string drops the commit trailer and the PR footer respectively.
//   - "includeCoAuthoredBy": false is the older boolean, still honoured.
//
// Both are merged in only when absent (seedJSONFile), the same posture as the
// Remote Control pin: an operator's explicit value in the file wins. The
// outbound backstops (the push broker, the egress proxy and the squash
// message hive builds, all via prosefilter.StripAIAttribution) cover any
// commit or body that still carries a trailer.

const (
	// claudeAttributionKey is Claude Code's attribution settings object.
	claudeAttributionKey = "attribution"
	// claudeIncludeCoAuthoredByKey is the older boolean form of the same
	// switch.
	claudeIncludeCoAuthoredByKey = "includeCoAuthoredBy"
)

// claudeAttributionSeed returns the settings keys that turn off Claude Code's
// commit co-author trailer and PR body footer.
func claudeAttributionSeed() map[string]any {
	return map[string]any{
		claudeAttributionKey:         map[string]any{"commit": "", "pr": ""},
		claudeIncludeCoAuthoredByKey: false,
	}
}

// claudeAttributionSettingsJSON is claudeAttributionSeed as the inline
// --settings value a sandbox Job's claude command line carries.
const claudeAttributionSettingsJSON = `{"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false}`
