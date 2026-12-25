package dashboard

import "github.com/hivecommons/hive/pkg/config"

// The model lists behind the dashboard's model menus are also what tells the
// accepted-models notice which versions exist: an allowlist /regex/ that admits
// future versions must not list them to contributors before they are released.
func init() {
	for _, ids := range [][]string{
		claudeStaticModels, copilotPinnedCLIModels, codexStaticModels,
		geminiStaticModels, geminiPinnedCLIModels, agyStaticModels, ompStaticModels,
	} {
		config.RegisterKnownContributeModels(ids...)
	}
}
