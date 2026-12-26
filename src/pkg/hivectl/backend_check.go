package hivectl

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// BackendCheckSchemaV1 versions the data of `hivectl backends check`.
const BackendCheckSchemaV1 = "hive.backend-check/v1"

// backendBinaries maps each backend in config/backends.conf to the executable
// it runs. A backend not listed here runs an executable of its own name.
var backendBinaries = map[string]string{
	"kiro":    "kiro-cli",
	"litellm": "claude", // Claude Code pointed at a LiteLLM proxy
}

// KnownBackends mirrors KNOWN_BACKENDS in config/backends.conf, so a machine
// with no checkout can still name them.
var KnownBackends = []string{
	"claude", "copilot", "goose", "codex", "agy", "bob", "pi", "aider", "litellm",
	"opencode", "kilo", "muse", "omp", "openhands", "omnigent", "cline", "qwen",
	"crush", "droid", "codewhale", "kiro", "grok", "hermes", "openclaw",
}

// BackendCheck is the result of the checkout-free backend check
// (hivecommons/hive#24846 H24).
type BackendCheck struct {
	Schema   string `json:"schema" yaml:"schema"`
	Backend  string `json:"backend" yaml:"backend"`
	Binary   string `json:"binary" yaml:"binary"`
	Found    bool   `json:"found" yaml:"found"`
	Path     string `json:"path,omitempty" yaml:"path,omitempty"`
	Recorded bool   `json:"recorded" yaml:"recorded"`
	// Scope says what the check did not do, so a pass is not read as a
	// preflight: the Justfile recipe also runs the model and the sandbox.
	Scope string `json:"scope" yaml:"scope"`
}

// BackendCheckScope is the honest limit of the checkout-free check.
const BackendCheckScope = "executable on PATH only; the full preflight (model call, sandbox) is `just contribute-check`"

// ErrUnknownBackend is returned for a name outside KnownBackends.
var ErrUnknownBackend = errors.New("unknown backend")

// BackendBinary returns the executable a backend runs.
func BackendBinary(backend string) string {
	if bin, ok := backendBinaries[backend]; ok {
		return bin
	}
	return backend
}

// CheckBackend looks for the backend's executable with lookPath (exec.LookPath
// when nil) and, when found and record is true, adds the backend to
// checked-backends so relays may use it. It needs no repository checkout.
func (s *ProfileStore) CheckBackend(backend string, record bool, lookPath func(string) (string, error)) (BackendCheck, error) {
	backend = strings.TrimSpace(backend)
	known := false
	for _, name := range KnownBackends {
		if name == backend {
			known = true
			break
		}
	}
	if !known {
		return BackendCheck{}, fmt.Errorf("%w %q (known: %s)", ErrUnknownBackend, backend, strings.Join(KnownBackends, ", "))
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	res := BackendCheck{Schema: BackendCheckSchemaV1, Backend: backend, Binary: BackendBinary(backend), Scope: BackendCheckScope}
	path, err := lookPath(res.Binary)
	if err != nil {
		return res, nil
	}
	res.Found, res.Path = true, path
	if record {
		if err := s.recordCheckedBackend(backend); err != nil {
			return res, err
		}
		res.Recorded = true
	}
	return res, nil
}

// recordCheckedBackend appends a name to checked-backends, as the Justfile
// recipe does, without duplicating it.
func (s *ProfileStore) recordCheckedBackend(backend string) error {
	existing, err := s.CheckedBackends()
	if err != nil {
		return err
	}
	for _, name := range existing {
		if name == backend {
			return nil
		}
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("record checked backend: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, checkedBackendsFileName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("record checked backend: %w", err)
	}
	if _, err := fmt.Fprintln(f, backend); err != nil {
		_ = f.Close()
		return fmt.Errorf("record checked backend: %w", err)
	}
	return f.Close()
}

// BackendListing is one row of `hivectl backends list`.
type BackendListing struct {
	Backend string `json:"backend" yaml:"backend"`
	Binary  string `json:"binary" yaml:"binary"`
	Found   bool   `json:"found" yaml:"found"`
	Checked bool   `json:"checked" yaml:"checked"`
}

// ListBackends reports, for every known backend, whether its executable is on
// PATH and whether relays may use it.
func (s *ProfileStore) ListBackends(lookPath func(string) (string, error)) ([]BackendListing, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	checked, err := s.CheckedBackends()
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, name := range checked {
		set[name] = true
	}
	out := make([]BackendListing, 0, len(KnownBackends))
	for _, name := range KnownBackends {
		bin := BackendBinary(name)
		_, err := lookPath(bin)
		out = append(out, BackendListing{Backend: name, Binary: bin, Found: err == nil, Checked: set[name]})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Checked && !out[j].Checked })
	return out, nil
}
