package dashboard

import (
	"github.com/hivecommons/hive/pkg/config"
)

// featuresRossoctlBody is the Rossoctl backend part of the Settings, Features
// PUT (rossoctl.* in hive.yaml). A nil pointer leaves the key alone. The
// runtime is built at boot, so a saved change applies after a restart.
type featuresRossoctlBody struct {
	RossoctlEnabled    *bool   `json:"rossoctlEnabled"`
	RossoctlControlURL *string `json:"rossoctlControlUrl"`
	RossoctlHarnessURL *string `json:"rossoctlHarnessUrl"`
	RossoctlTokenEnv   *string `json:"rossoctlTokenEnv"`
}

// prepare validates the patched block with the config package's own rules, so
// the dialog accepts exactly what hive.yaml would load.
func (b featuresRossoctlBody) prepare(cur config.RossoctlConfig) (func(*config.Config), error) {
	next := cur
	if b.RossoctlEnabled != nil {
		next.Enabled = *b.RossoctlEnabled
	}
	if b.RossoctlControlURL != nil {
		next.ControlURL = *b.RossoctlControlURL
	}
	if b.RossoctlHarnessURL != nil {
		next.HarnessURL = *b.RossoctlHarnessURL
	}
	if b.RossoctlTokenEnv != nil {
		next.TokenEnv = *b.RossoctlTokenEnv
	}
	if err := next.Validate(); err != nil {
		return nil, err
	}
	return func(cfg *config.Config) { cfg.Rossoctl = next }, nil
}

// featuresRossoctlResponse is the GET side. restartRequired is always true:
// the backend is selected when the runtime is built at boot.
func featuresRossoctlResponse(cfg *config.Config) map[string]interface{} {
	return map[string]interface{}{
		"rossoctlEnabled":         cfg.Rossoctl.Enabled,
		"rossoctlControlUrl":      cfg.Rossoctl.ControlURL,
		"rossoctlHarnessUrl":      cfg.Rossoctl.HarnessURL,
		"rossoctlTokenEnv":        cfg.Rossoctl.TokenEnv,
		"rossoctlTokenEnvDefault": config.DefaultRossoctlTokenEnv,
		"rossoctlRestartRequired": true,
	}
}
