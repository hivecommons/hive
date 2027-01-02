package config

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// IntendedConfig is the persisted configuration the config-drift reconcile
// (hivecommons/hive#29523, section 3) compares the live config against: the
// files a restart would read, parsed layer by layer. It is a pure read —
// nothing here loads, validates, stamps or replaces the running config, so a
// reconcile pass can run every few minutes without side effects.
type IntendedConfig struct {
	// Primary is the boot-input file (PersistedConfigPath: the runtime config
	// on the PVC once it exists, else the resolved config path), parsed.
	// Never nil on a successful load: a restart always boots from something.
	Primary *Config
	// PrimaryPath names the file Primary was read from.
	PrimaryPath string
	// Overlay is the dashboard overlay (DashboardOverlayFile), parsed. Nil
	// when the file is absent — an established deployment has one only in
	// Kubernetes. An overlay that exists but does not parse is treated as
	// absent, matching MergeLayersYAML, with the reason recorded below.
	Overlay *Config
	// OverlayPath names the file Overlay was read from ("" when absent).
	OverlayPath string
	// OverlayRejectReason is non-empty when an overlay file exists but could
	// not be parsed, so the reconcile knowingly ignores it.
	OverlayRejectReason string
}

// LoadIntendedForReconcile reads the persisted configuration layers a
// restart would boot from, without touching the running config: the
// boot-input file (PersistedConfigPath over sourcePath) and the dashboard
// overlay (DashboardOverlayFile). The caller resolves the field-by-field
// intent (the last layer that carries a key wins, the boot merge's rule) —
// see pkg/configdrift.Evaluate.
//
// The per-agent overlay files and config.env are not read: the former
// contributes agents only, and the latter's fixed key set
// (applyConfigEnv) carries none of the reconciled fields, so for every
// reconciled key these two layers are the complete persisted intent.
func LoadIntendedForReconcile(sourcePath string) (*IntendedConfig, error) {
	primaryPath := PersistedConfigPath(sourcePath)
	primaryYAML, err := os.ReadFile(primaryPath)
	if err != nil {
		return nil, fmt.Errorf("reading persisted config %s: %w", primaryPath, err)
	}
	primary, err := parseConfigYAML(primaryYAML)
	if err != nil {
		return nil, fmt.Errorf("parsing persisted config %s: %w", primaryPath, err)
	}
	out := &IntendedConfig{Primary: primary, PrimaryPath: primaryPath}

	overlayYAML, err := os.ReadFile(DashboardOverlayFile)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("reading dashboard overlay %s: %w", DashboardOverlayFile, err)
		}
		return out, nil
	}
	overlay, err := parseConfigYAML(overlayYAML)
	if err != nil {
		// A malformed overlay is drift-irrelevant the same way it is
		// boot-irrelevant (MergeLayersYAML falls back to the seed): record
		// why and reconcile against the primary alone. The boot path already
		// logs this loudly; the reconcile only reports it.
		out.OverlayRejectReason = "overlay is not valid YAML: " + err.Error()
		return out, nil
	}
	out.Overlay = overlay
	out.OverlayPath = DashboardOverlayFile
	return out, nil
}

// parseConfigYAML parses one layer's YAML exactly the way the load path
// parses it — env vars expanded first, then unmarshalled — so a value
// written as ${VAR} reads the same on both sides of the reconcile.
func parseConfigYAML(data []byte) (*Config, error) {
	var cfg Config
	if err := yaml.Unmarshal([]byte(expandEnvVars(string(data))), &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}
