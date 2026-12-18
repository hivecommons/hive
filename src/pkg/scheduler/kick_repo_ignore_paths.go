package scheduler

import (
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// repoIgnorePathsKickNotes renders the per-repo path ignore list into a kick
// (hivecommons/hive#21574). Only repos that declare a list produce text, so a
// hive that does not use the feature gets an empty string and a byte-identical
// prompt.
func repoIgnorePathsKickNotes(cfg *config.Config, org string, repos []string) string {
	if cfg == nil || len(repos) == 0 {
		return ""
	}
	var b strings.Builder
	for _, repo := range repos {
		full := config.QualifyRepo(org, repo)
		section := cfg.IgnorePathsPromptSection(full)
		if section == "" {
			continue
		}
		if b.Len() == 0 {
			b.WriteString("\n")
		}
		b.WriteString("For " + full + ":\n")
		b.WriteString(section)
	}
	return b.String()
}
