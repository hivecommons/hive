package dashboard

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/tokens"
)

// Token-metering source settings (tokens.source, hivecommons/hive#26111).
//
// GET/PUT /api/config/tokens/source read and change where token usage is read
// from: the mode, the backends ccusage covers, the backends run side by side
// with Hive's scanners (the report-only parallel run) and the bounds of one
// ccusage scan. A change is validated, applied to the running token collector
// and saved, so it needs no restart and survives one. Before this endpoint
// the block could only be edited in hive.yaml and was read once at boot.
//
// The binary path and version are not writable here: a PUT that switches the
// mode on fills them with the binary the image bundles
// (config.BundledCCUsagePath, config.PinnedCCUsageVersion) when the block has
// none, and keeps what hive.yaml already holds. An API caller therefore never
// names a program for the hive to run.
//
// Every mode reports the same totals today: the parallel run is report-only,
// so nothing saved here changes a total or budget input.

const (
	auditConfigTokensSource = "config_tokens_source"      // #nosec G101 -- an audit action name about token usage metering, not a credential.
	tokensSourceConfigPath  = "/api/config/tokens/source" // #nosec G101 -- a route path about token usage metering, not a credential.
)

func (s *Server) registerTokensSourceRoutes() {
	s.mux.HandleFunc("GET "+tokensSourceConfigPath, s.handleTokensSourceGet)
	s.mux.HandleFunc("PUT "+tokensSourceConfigPath, s.handleTokensSourcePut)
}

// TokenSourceDiffSettings resolves tokens.source into the settings the token
// collector's parallel run takes. Boot (cmd/hive) and the settings endpoint
// both apply the block through it, so a saved change and a restart agree.
func TokenSourceDiffSettings(t config.TokensConfig) tokens.SourceDiffSettings {
	if t.Source == nil {
		return tokens.SourceDiffSettings{Mode: config.TokenSourceModeCurrent}
	}
	cc := t.Source.CCUsage
	return tokens.SourceDiffSettings{
		Mode:           t.SourceMode(),
		Path:           cc.Path,
		Version:        cc.Version,
		Backends:       append([]string(nil), cc.Backends...),
		ParallelDiff:   append([]string(nil), cc.ParallelDiff...),
		Timeout:        cc.ScanTimeout(),
		MaxOutputBytes: cc.ScanMaxOutputBytes(),
	}
}

// tokensSourceSectionResponse is the tokens.source block with defaults
// resolved, for the endpoint and for the Settings dialog's Budget tab.
func (s *Server) tokensSourceSectionResponse(cfg *config.Config) map[string]interface{} {
	var cc config.CCUsageSourceConfig
	if cfg.Tokens.Source != nil {
		cc = cfg.Tokens.Source.CCUsage
	}
	covered := make([]string, 0, len(config.CCUsageBackends))
	for b := range config.CCUsageBackends {
		covered = append(covered, b)
	}
	sort.Strings(covered)
	active := false
	if s != nil && s.deps != nil && s.deps.Tokens != nil {
		active = s.deps.Tokens.SourceDiffEnabled()
	}
	return map[string]interface{}{
		"mode":  cfg.Tokens.SourceMode(),
		"modes": config.TokenSourceModes,
		"ccusage": map[string]interface{}{
			"path":                      cc.Path,
			"version":                   cc.Version,
			"backends":                  nonNilStrings(cc.Backends),
			"parallel_diff":             nonNilStrings(cc.ParallelDiff),
			"timeout_seconds":           cc.TimeoutSeconds,
			"timeout_seconds_effective": cc.ScanTimeoutSeconds(),
			"max_output_mib":            cc.MaxOutputMiB,
			"max_output_mib_effective":  cc.ScanMaxOutputMiB(),
		},
		// bundled_path and bundled_version are what a PUT fills in when the
		// block names no binary.
		"bundled_path":    config.BundledCCUsagePath,
		"bundled_version": config.PinnedCCUsageVersion,
		// covered_backends is every backend the pinned ccusage can read.
		"covered_backends": covered,
		// parallel_run_active is whether the running collector has the
		// report-only parallel run switched on right now.
		"parallel_run_active": active,
		"report_only":         true,
	}
}

func (s *Server) handleTokensSourceGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, s.tokensSourceSectionResponse(s.deps.Config))
}

// tokensSourceBody is the PUT body. Every field is optional; an absent field
// leaves that setting as it is. A list replaces the stored list whole.
type tokensSourceBody struct {
	Mode           *string   `json:"mode"`
	Backends       *[]string `json:"backends"`
	ParallelDiff   *[]string `json:"parallel_diff"`
	TimeoutSeconds *int      `json:"timeout_seconds"`
	MaxOutputMiB   *int      `json:"max_output_mib"`
}

func (s *Server) handleTokensSourcePut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body tokensSourceBody
	defer closeHTTPBody(r.Body)
	r.Body = http.MaxBytesReader(w, r.Body, maxDecodeBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		jsonError(w, "invalid body: expected {mode, backends, parallel_diff, timeout_seconds, max_output_mib}; no other field is accepted (the binary path and version are not set through this endpoint): "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		jsonError(w, "invalid body: expected one JSON object", http.StatusBadRequest)
		return
	}

	cfg := s.deps.Config
	before := cfg.Tokens.Source
	next, err := applyTokensSourceBody(before, body)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	changes := tokensSourceChanges(before, next)
	if len(changes) == 0 {
		jsonResponse(w, s.tokensSourceSectionResponse(cfg))
		return
	}

	// Apply to the running collector first: a block the collector refuses
	// (a sessions directory ccusage cannot follow, for example) is a 400 with
	// nothing changed, in memory or on disk.
	collector := s.deps.Tokens
	if collector != nil {
		if err := collector.SetSourceDiff(TokenSourceDiffSettings(config.TokensConfig{Source: next})); err != nil {
			jsonError(w, "token source settings refused: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	cfg.Tokens.Source = next
	if status, err := s.saveConfigStrict(); err != nil {
		cfg.Tokens.Source = before
		if collector != nil {
			if rerr := collector.SetSourceDiff(TokenSourceDiffSettings(config.TokensConfig{Source: before})); rerr != nil {
				s.logger.Error("failed to restore the token source settings after a failed save", "error", rerr)
			}
		}
		s.logger.Error("failed to persist config after tokens.source update", "error", err)
		jsonError(w, "token source settings were not saved and nothing changed: "+err.Error(), status)
		return
	}
	s.auditFromRequest(r, auditConfigTokensSource, auditDetail("section", "tokens_source", "changes", strings.Join(changes, "; ")), "")
	s.refreshAndPersist()
	jsonResponse(w, s.tokensSourceSectionResponse(cfg))
}

// applyTokensSourceBody returns the block the body asks for, built on a copy
// of current so a refused body changes nothing.
func applyTokensSourceBody(current *config.TokenSourceConfig, body tokensSourceBody) (*config.TokenSourceConfig, error) {
	next := &config.TokenSourceConfig{}
	if current != nil {
		*next = *current
		next.CCUsage.Backends = append([]string(nil), current.CCUsage.Backends...)
		next.CCUsage.ParallelDiff = append([]string(nil), current.CCUsage.ParallelDiff...)
	}
	if body.Mode != nil {
		mode := strings.ToLower(strings.TrimSpace(*body.Mode))
		known := false
		for _, m := range config.TokenSourceModes {
			known = known || m == mode
		}
		if !known {
			return nil, fmt.Errorf("mode %q: want one of %s", *body.Mode, strings.Join(config.TokenSourceModes, ", "))
		}
		next.Mode = mode
	}
	if body.Backends != nil {
		next.CCUsage.Backends = normalizeBackendList(*body.Backends)
	}
	if body.ParallelDiff != nil {
		next.CCUsage.ParallelDiff = normalizeBackendList(*body.ParallelDiff)
	}
	if body.TimeoutSeconds != nil {
		next.CCUsage.TimeoutSeconds = *body.TimeoutSeconds
	}
	if body.MaxOutputMiB != nil {
		next.CCUsage.MaxOutputMiB = *body.MaxOutputMiB
	}
	if err := next.CCUsage.ValidateSelection(); err != nil {
		return nil, err
	}
	resolved := config.TokensConfig{Source: next}
	if resolved.SourceMode() != config.TokenSourceModeCurrent {
		// Switching ccusage on: name the bundled binary unless hive.yaml
		// already names one.
		if strings.TrimSpace(next.CCUsage.Path) == "" {
			next.CCUsage.Path = config.BundledCCUsagePath
		}
		if strings.TrimSpace(next.CCUsage.Version) == "" {
			next.CCUsage.Version = config.PinnedCCUsageVersion
		}
	}
	if err := resolved.ValidateSource(); err != nil {
		return nil, err
	}
	return next, nil
}

// normalizeBackendList trims, lower-cases and de-duplicates backend names,
// keeping their order. The result is never nil.
func normalizeBackendList(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, b := range in {
		b = strings.ToLower(strings.TrimSpace(b))
		if b == "" || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	return out
}

// tokensSourceChanges lists each setting that differs, before and after, for
// the audit entry. An empty result means the PUT changed nothing.
func tokensSourceChanges(before, after *config.TokenSourceConfig) []string {
	var b, a config.TokenSourceConfig
	if before != nil {
		b = *before
	}
	if after != nil {
		a = *after
	}
	var out []string
	add := func(name, was, now string) {
		if was != now {
			out = append(out, fmt.Sprintf("%s: %q -> %q", name, was, now))
		}
	}
	add("mode", config.TokensConfig{Source: &b}.SourceMode(), config.TokensConfig{Source: &a}.SourceMode())
	add("ccusage.path", b.CCUsage.Path, a.CCUsage.Path)
	add("ccusage.version", b.CCUsage.Version, a.CCUsage.Version)
	add("ccusage.backends", strings.Join(b.CCUsage.Backends, ","), strings.Join(a.CCUsage.Backends, ","))
	add("ccusage.parallel_diff", strings.Join(b.CCUsage.ParallelDiff, ","), strings.Join(a.CCUsage.ParallelDiff, ","))
	add("ccusage.timeout_seconds", fmt.Sprint(b.CCUsage.TimeoutSeconds), fmt.Sprint(a.CCUsage.TimeoutSeconds))
	add("ccusage.max_output_mib", fmt.Sprint(b.CCUsage.MaxOutputMiB), fmt.Sprint(a.CCUsage.MaxOutputMiB))
	return out
}
