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
	// PrimaryPresence records which dotted keys the primary's raw YAML
	// carries. A parsed Config cannot tell a key explicitly set to its zero
	// value (enabled: false, max: 0) from an absent one — both read as the
	// zero value — while the boot merge copies the higher layer wholesale,
	// so such a key still wins there; the reconcile needs the presence fact
	// to resolve the winning layer the way a restart would. Never nil on a
	// successful load (an empty file carries no keys).
	PrimaryPresence KeyPresence
	// Overlay is the dashboard overlay (DashboardOverlayFile), parsed. Nil
	// when the file is absent — an established deployment has one only in
	// Kubernetes. An overlay that exists but is not the persisted intent —
	// it does not parse, it fails the boot path's plausibility guard
	// (OverlayIsPlausible: a truncated write or a file that is not a hive
	// config), or it is stale under the who-edited-last rule (its
	// hive-overlay-base header no longer matches the primary: the config
	// file was edited after the overlay was saved, so the reload keeps the
	// config file's blocks and a restart of an established hive boots from
	// the primary alone) — is treated as absent here too, with the reason
	// recorded below.
	Overlay *Config
	// OverlayPath names the file Overlay was read from ("" when absent).
	OverlayPath string
	// OverlayPresence is PrimaryPresence for the overlay. Nil when the
	// overlay is absent or could not be parsed.
	OverlayPresence KeyPresence
	// OverlayRejectReason is non-empty when an overlay file exists but the
	// reconcile knowingly ignores it: it could not be parsed, it failed the
	// boot path's plausibility guard, or it is stale under the
	// who-edited-last rule (see Overlay).
	OverlayRejectReason string
}

// KeyPresence records which dotted key paths one layer's raw YAML carries.
// Only key existence is recorded — values are irrelevant — because presence
// is the fact a parsed Config cannot express for a plain bool or int field:
// an explicit enabled: false (or max: 0) and an absent key both parse to the
// zero value, while the boot merge (mergeLayers starts from the overlay
// wholesale) lets the explicit zero win over a lower layer's value. The
// config-drift reconcile resolves the winning layer by this fact so it reads
// an off switch as an off switch instead of reporting a false drift every
// pass.
type KeyPresence map[string]bool

// Has reports whether the layer carries the dotted key.
func (p KeyPresence) Has(field string) bool { return p != nil && p[field] }

// ParseKeyPresence records every dotted key path a YAML document carries,
// nesting joined with dots (review.reviewers.autoscale.max). Mapping keys
// inside sequences are not dotted paths and are skipped, as are their
// subtrees. The document must be the same text the layer's Config was parsed
// from, so a value written as ${VAR} expands to the same shape on both sides.
func ParseKeyPresence(data []byte) (KeyPresence, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	out := KeyPresence{}
	collectPresence(&doc, "", out)
	return out, nil
}

// collectPresence walks a YAML node tree recording every dotted key path.
func collectPresence(node *yaml.Node, prefix string, out KeyPresence) {
	if node == nil || len(node.Content) == 0 {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode:
		collectPresence(node.Content[0], prefix, out)
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			path := key.Value
			if prefix != "" {
				path = prefix + "." + path
			}
			out[path] = true
			collectPresence(value, path, out)
		}
	}
}

// LoadIntendedForReconcile reads the persisted configuration layers a
// restart would boot from, without touching the running config: the
// boot-input file (PersistedConfigPath over sourcePath) and the dashboard
// overlay (DashboardOverlayFile). An overlay the running config and a restart
// would not apply — it does not parse, it fails the plausibility guard
// mergeLayers applies (OverlayIsPlausible), or it is stale under the
// who-edited-last rule the live load path enforces (overlayReconciledWith:
// the config file changed after the overlay was saved, so the reload keeps
// the config file's blocks and a restart of an established hive boots from
// the primary alone) — is left nil with the reason in OverlayRejectReason,
// so the reconcile never attributes persisted intent to a file whose values
// neither runs. The caller resolves the field-by-field intent (the last
// layer that carries a key wins, the boot merge's rule) — see
// pkg/configdrift.Evaluate.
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
	primary, primaryPresence, err := parseConfigYAML(primaryYAML)
	if err != nil {
		return nil, fmt.Errorf("parsing persisted config %s: %w", primaryPath, err)
	}
	out := &IntendedConfig{Primary: primary, PrimaryPath: primaryPath, PrimaryPresence: primaryPresence}

	overlayYAML, err := os.ReadFile(DashboardOverlayFile)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("reading dashboard overlay %s: %w", DashboardOverlayFile, err)
		}
		return out, nil
	}
	overlay, overlayPresence, err := parseConfigYAML(overlayYAML)
	if err != nil {
		// A malformed overlay is drift-irrelevant the same way it is
		// boot-irrelevant (MergeLayersYAML falls back to the seed): record
		// why and reconcile against the primary alone. The boot path already
		// logs this loudly; the reconcile only reports it.
		out.OverlayRejectReason = "overlay is not valid YAML: " + err.Error()
		return out, nil
	}
	if reason := overlayRejectReason(overlay); reason != "" {
		// A parseable but implausible overlay — a truncated write, or a file
		// that is not a hive config — is discarded at boot (mergeLayers falls
		// back rather than merge it), so it is not persisted intent here
		// either: reconciling against it would report drift a restart cannot
		// produce. Mirror the gate, record why, and let the primary speak
		// alone. The boot path already logs a rejection loudly; the reconcile
		// only reports it.
		out.OverlayRejectReason = reason
		return out, nil
	}
	// The who-edited-last rule (#29504 gap 3, the #29596 review's blocker):
	// the live load path adopts an overlay block only while the config file
	// still holds the content the overlay's hive-overlay-base header recorded
	// (overlayReconciledWith), and a restart of an established hive boots from
	// the primary alone — so an overlay whose header no longer matches the
	// primary is a stale edit neither the reload nor a restart applies.
	// Counting it as persisted intent would report exactly the false drift
	// this reconcile exists to catch: an operator hand-edits the runtime
	// config to max=5, the reload keeps the edit and a restart would run 5,
	// yet the stale overlay (still carrying the pre-edit max=1) would be
	// named the persisted winner with a "live 5, persisted 1
	// (dashboard-overlay)" warn every pass. Mirror the predicate — including
	// its in-memory held-write exception, shared with the save path in this
	// same process — and let the primary speak alone when it fires.
	decoded := &decodedOverlay{}
	if base, ok := parseOverlayBase(overlayYAML); ok {
		decoded.base = &base
	}
	if !overlayReconciledWith(decoded, primaryYAML) {
		out.OverlayRejectReason = "the config file changed after the overlay was saved (or the overlay has no hive-overlay-base line), so the reload and a restart keep the config file's blocks"
		return out, nil
	}
	out.Overlay = overlay
	out.OverlayPath = DashboardOverlayFile
	out.OverlayPresence = overlayPresence
	return out, nil
}

// parseConfigYAML parses one layer's YAML exactly the way the load path
// parses it — env vars expanded first, then unmarshalled — so a value
// written as ${VAR} reads the same on both sides of the reconcile. It also
// records the expanded document's key presence, which must come from the
// same text: env expansion can change a value's shape, and presence and
// parse must agree on it.
func parseConfigYAML(data []byte) (*Config, KeyPresence, error) {
	expanded := []byte(expandEnvVars(string(data)))
	var cfg Config
	if err := yaml.Unmarshal(expanded, &cfg); err != nil {
		return nil, nil, err
	}
	presence, err := ParseKeyPresence(expanded)
	if err != nil {
		return nil, nil, err
	}
	return &cfg, presence, nil
}
