package workflowmodel

// This file holds the lineage half of metadata (hivecommons/hive#28760):
// where a workflow came from and what it assumes about the forge it was
// written for. It describes and never decides: the compiler and the
// evaluator run on neutral facts only and never read this block, so
// removing it changes no verdict, and a model with and without it compiles
// to the same profile. That is also why it lives in metadata and not in
// spec: the compiled profile and Model.Hash are made from spec alone, and a
// block in spec would change every hash, so published entries would fail to
// import again (hivecommons/hive#28696).

// Lineage records where a model came from and what it assumes. Every field
// is optional; a model with no block at all simply has none of this
// recorded, and readers say so instead of staying silent.
type Lineage struct {
	// Forge is the forge the model was written against and read from.
	Forge LineageForge `json:"forge,omitzero"`
	// Repository is the source repository the model was read at
	// (owner/name), which may differ from spec.scope.repository once the
	// model is bound elsewhere.
	Repository string `json:"repository,omitempty"`
	// Commit is the commit the sources were read at.
	Commit string `json:"commit,omitempty"`
	// ReadAt is the date of the read (YYYY-MM-DD).
	ReadAt string `json:"readAt,omitempty"`
	// DerivedFrom is every input the model was derived from: CI files,
	// ownership files, branch rules, templates, a written spec. Kind is an
	// open vocabulary (LineageSource kinds below); path is repo-relative
	// and may be empty for an input that is not a file.
	DerivedFrom []LineageSource `json:"derivedFrom,omitempty"`
	// Made says which tool made the model and how.
	Made *LineageMade `json:"made,omitempty"`
	// ForkedFrom names the workflow this one was copied from.
	ForkedFrom *LineageFork `json:"forkedFrom,omitempty"`
	// EditedSince says the model was edited by hand after it was made or
	// copied. A re-ingest or a re-import does not set it.
	EditedSince bool `json:"editedSince,omitempty"`
	// Assumptions are the forge facts the model leans on that not every
	// forge offers. Binding or importing it somewhere a fact is not
	// available warns; it never refuses.
	Assumptions []LineageAssumption `json:"assumptions,omitempty"`
}

// LineageForge is the forge a model came from. Kind is one of the
// forge.Kind values (github, gitlab, gitea, forgejo) or "other"; host is
// the instance (github.com, a GHES or GitLab host).
type LineageForge struct {
	Kind string `json:"kind,omitempty"`
	Host string `json:"host,omitempty"`
}

// LineageSource is one input a model was derived from.
type LineageSource struct {
	Kind string `json:"kind"`
	Path string `json:"path,omitempty"`
}

// Kinds of derivedFrom entry the hive's own ingests write. The vocabulary
// is open: a model may name inputs the hive does not read itself (GitLab CI
// files, Prow or Tide configuration, release configuration, …).
const (
	LineageKindGitHubActions       = "github-actions"
	LineageKindTekton              = "tekton"
	LineageKindBranchRules         = "branch-rules"
	LineageKindCodeowners          = "codeowners"
	LineageKindOwners              = "owners"
	LineageKindIssueTemplates      = "issue-templates"
	LineageKindPullRequestTemplate = "pull-request-template"
	LineageKindContributing        = "contributing"
	LineageKindLabels              = "labels"
	LineageKindSettings            = "settings"
	LineageKindSpec                = "spec"
)

// LineageMade says how the model was made and by what. How is one of
// ingested, curated, forked or generated.
type LineageMade struct {
	How     string `json:"how,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Version string `json:"version,omitempty"`
}

// How a model was made.
const (
	LineageHowIngested  = "ingested"
	LineageHowCurated   = "curated"
	LineageHowForked    = "forked"
	LineageHowGenerated = "generated"
)

// LineageFork names the workflow a model was copied from.
type LineageFork struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// LineageAssumption is one forge fact a model leans on. NativeOn lists the
// forges where the fact holds natively, as documentation for the reader;
// what a forge actually offers is asked of its adapter (pkg/forge), not of
// this list. Elsewhere names the fallback on a forge without the fact.
type LineageAssumption struct {
	ID        string   `json:"id"`
	Fact      string   `json:"fact"`
	Text      string   `json:"text,omitempty"`
	NativeOn  []string `json:"nativeOn,omitempty"`
	Elsewhere string   `json:"elsewhere,omitempty"`
}

// Diagnostic codes for the warnings a lineage block can raise at bind or
// import time (hivecommons/hive#28760, in the style of gate-not-enforced,
// #28682). They are never compile diagnostics: the compiler does not read
// lineage.
const (
	// CodeLineageMissing says the model carries no lineage block, so its
	// source and assumptions are not recorded.
	CodeLineageMissing = "lineage-missing"
	// CodeAssumptionNotAvailable says an assumption leans on a forge fact
	// the target repository's forge does not report.
	CodeAssumptionNotAvailable = "assumption-not-available"
)
