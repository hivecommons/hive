package speckit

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
	// under: the documented Spec Kit project state (the feature.json pointer
	// plus the feature directory's SDD artifacts) as of the pinned release
	// (v1.4.9).
	ContractRevision = "speckit-status/v1"
	// EngineName identifies Spec Kit as the producing engine on the receipt
	// and in the planengine registry.
	EngineName = config.RunsEngineSpecKit
	// engineVersion is the CLI version the engine is built against; the
	// project state carries no version, so it is the pinned release.
	engineVersion = PinnedVersion
)

// Engine answers the stage observer's questions about Spec Kit features from
// the documented project state (see the package comment). It never sees a
// lease: identity, task id and generation stay on the Hive side of the
// boundary (ADR-0021).
type Engine struct {
	binary string
}

// NewEngine returns the Spec Kit engine. binary is the CLI name Probe
// reports; an empty one probes the default binary.
func NewEngine(binary string) *Engine { return &Engine{binary: binary} }

// Name is the registry name and the receipt's Engine.Name.
func (e *Engine) Name() string { return EngineName }

// ContractRevision is the status contract every receipt is stamped with.
func (e *Engine) ContractRevision() string { return ContractRevision }

// EngineVersion is the receipt's Engine.Version.
func (e *Engine) EngineVersion() string { return engineVersion }

// ProvenanceQuery names the state that reproduces the status a receipt was
// built from: the active feature's mapped artifact file. The report covers
// the feature, so kind does not appear.
func (e *Engine) ProvenanceQuery(kind, artifact string) string {
	file := specArtifact
	if kind == KindPlan {
		file = tasksArtifact
	}
	return EngineName + " feature " + artifact + " artifact " + file
}

// Probe reports presence and version for the dashboard status card.
func (e *Engine) Probe(ctx context.Context) (planengine.ProbeResult, error) {
	result, err := Probe(ctx, e.binary)
	return planengine.ProbeResult(result), err
}

// Status returns the mapped artifact's document status in dir's Spec Kit
// project.
func (e *Engine) Status(_ context.Context, dir, kind, artifact string) (planengine.ArtifactStatus, error) {
	return Status(dir, kind, artifact)
}

// ExportPlan parses the feature's checkbox task list from tasks.md.
func (e *Engine) ExportPlan(_ context.Context, dir, artifact string) (planengine.Plan, error) {
	return ExportPlan(dir, artifact)
}

// ReadSpec returns the body of the feature's spec.md.
func (e *Engine) ReadSpec(_ context.Context, dir, artifact string) (string, error) {
	return ReadSpec(dir, artifact)
}

// ResolveArtifact maps Hive's run slug to the Spec Kit feature name.
func (e *Engine) ResolveArtifact(_ context.Context, dir, kind, slug string) (string, error) {
	return ResolveArtifact(dir, kind, slug)
}

// ArtifactName is the Spec Kit feature a run key is polled under: a
// worksource run key becomes the CLI-safe slug, every other spelling is
// polled as given.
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
