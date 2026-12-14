package openspec

import (
	"context"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/planengine"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Receipt constants. They are the engine's own spellings; the stage observer
// (pkg/planengine) stamps them on every receipt it builds for this engine.
const (
	// ContractRevision names the status contract the receipt was produced
	// under: the `openspec status --change <id> --json` artifact report of
	// the pinned release (v2.3.0).
	ContractRevision = "openspec-status/v1"
	// EngineName identifies OpenSpec as the producing engine on the receipt
	// and in the planengine registry.
	EngineName = config.RunsEngineOpenSpec
	// engineVersion is the CLI version the runner is built against; the
	// status report does not carry one, so it is the pinned release.
	engineVersion = PinnedVersion
)

// Engine answers the stage observer's questions about OpenSpec changes
// through the CLI. It never sees a lease: identity, task id and generation
// stay on the Hive side of the boundary (ADR-0021).
type Engine struct {
	binary string
	runner *Runner
}

// NewEngine returns the OpenSpec engine driving exec. binary is the CLI name
// Probe reports; an empty one probes the default binary.
func NewEngine(binary string, exec ExecFunc) *Engine {
	return &Engine{binary: binary, runner: &Runner{Exec: exec}}
}

// NewBinaryEngine returns the production engine shelling out to binary.
func NewBinaryEngine(binary string) *Engine { return NewEngine(binary, BinaryExec(binary)) }

// Name is the registry name and the receipt's Engine.Name.
func (e *Engine) Name() string { return EngineName }

// ContractRevision is the status contract every receipt is stamped with.
func (e *Engine) ContractRevision() string { return ContractRevision }

// EngineVersion is the receipt's Engine.Version.
func (e *Engine) EngineVersion() string { return engineVersion }

// ProvenanceQuery is the command that reproduces the status a receipt was
// built from. The report covers every artifact of the change, so kind does
// not appear.
func (e *Engine) ProvenanceQuery(_, artifact string) string {
	return strings.Join([]string{EngineName, verbStatus, flagChange, artifact, flagJSON}, " ")
}

// Probe reports presence and version for the dashboard status card.
func (e *Engine) Probe(ctx context.Context) (planengine.ProbeResult, error) {
	result, err := Probe(ctx, e.binary)
	return planengine.ProbeResult(result), err
}

// Status runs `openspec status --change <artifact> --json` in dir and returns
// the artifact the lease's kind maps to (specs or tasks) of that change.
func (e *Engine) Status(ctx context.Context, dir, kind, artifact string) (planengine.ArtifactStatus, error) {
	return e.runner.Status(ctx, dir, kind, artifact)
}

// ExportPlan reads a final change's task list from the apply instructions.
func (e *Engine) ExportPlan(ctx context.Context, dir, artifact string) (planengine.Plan, error) {
	return e.runner.ExportPlan(ctx, dir, artifact)
}

// ReadSpec returns the spec body of a final change, rendered from the
// change's structured deltas, for the checkpoint summary.
func (e *Engine) ReadSpec(ctx context.Context, dir, artifact string) (string, error) {
	return e.runner.ReadSpec(ctx, dir, artifact)
}

// ResolveArtifact maps Hive's run slug to the OpenSpec change id.
func (e *Engine) ResolveArtifact(ctx context.Context, dir, kind, slug string) (string, error) {
	return e.runner.ResolveArtifact(ctx, dir, kind, slug)
}

// ArtifactName is the OpenSpec change a run key is polled under: a worksource
// run key becomes the CLI-safe slug, every other spelling is polled as given.
func (e *Engine) ArtifactName(runKey string) string {
	if ref, ok := worksource.ParseKey(runKey); ok && ref.Repo != "" {
		return ref.ArtifactSlug()
	}
	return strings.TrimSpace(runKey)
}

var (
	_ planengine.Engine           = (*Engine)(nil)
	_ planengine.ArtifactNamer    = (*Engine)(nil)
	_ planengine.VersionedEngine  = (*Engine)(nil)
	_ planengine.ProvenanceEngine = (*Engine)(nil)
)
