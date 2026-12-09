// Package speckit is the Hive side of the Spec Kit planning engine
// (github/spec-kit), selected with runs.engine: speckit. It is an honest
// partial adapter: the specify CLI scaffolds projects and reports its own
// version, but it has no status verb for SDD artifacts, so the engine reads
// the project state Spec Kit itself documents and resolves:
//
//   - `.specify/feature.json` names the active feature directory
//     ({"feature_directory": "specs/001-name"}); scripts/python/common.py
//     read_feature_json_feature_directory resolves it and
//     docs/quickstart.md "Context Awareness" documents it.
//   - Feature directories live under `specs/` as `<number>-<name>` or
//     `<timestamp>-<name>` (scripts/python/create_new_feature.py).
//   - Each feature directory holds the SDD artifacts `spec.md`, `plan.md`
//     and `tasks.md` (docs/reference/agentic-sdd.md).
//   - `tasks.md` tracks work as checkbox lines `- [ ] T001 Description`,
//     grouped under `## Phase N:` headings, with `[P]` marking tasks that
//     may run in parallel (templates/tasks-template.md).
//
// What does not map, precisely:
//   - Spec Kit has no document lifecycle: an artifact exists or it does not,
//     so the engine reports final when the mapped file exists and draft
//     otherwise. The stale, superseded and archived refusal rows of
//     ADR-0021's failure-mapping table can never fire for this engine.
//   - `plan.md` (Spec Kit's design document) has no Hive stage analogue;
//     Hive's plan stage observes `tasks.md`, the implementable checklist.
//   - The checkbox state of `tasks.md` is implementation progress, not plan
//     completeness: the plan stage advances when the checklist exists, and
//     Hive's plan approval remains the gate before implement work.
//
// Contract boundary: where the spektacular engine answers everything through
// its CLI, this engine shells out only for the version probe; every fact
// about artifacts comes from the documented project state above, read inside
// the stage's WorkDir. The Hive-owned stage observer that drives this engine
// lives in pkg/planengine (ADR-0021).
package speckit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/planengine"
)

// PinnedVersion is the one Spec Kit release Hive's engine is built against
// (github/spec-kit v1.4.9, published 2026-12-08; the specify CLI ships as the
// specify-cli package on PyPI). The wheel digest the pin was verified against
// is recorded in src/docs/cli-pins.md, and pin_test.go keeps that row in step
// with this constant. Like openspec, the pin is not installed into the
// images: Spec Kit is an optional engine, so an operator installs the pinned
// release themselves (uv tool install specify-cli==1.4.9).
const PinnedVersion = "1.4.9"

// Artifact kinds the engine observes (ADR-0021's neutral kinds).
const (
	KindSpec = planengine.KindSpec
	KindPlan = planengine.KindPlan
)

// Project-state names Spec Kit documents (github/spec-kit):
// specifyDir/featureJSON name the active-feature state file, specsDir is the
// feature-directory root, and the three artifact files are the SDD documents
// each feature directory holds.
const (
	specifyDir    = ".specify"
	featureJSON   = "feature.json"
	specsDir      = "specs"
	specArtifact  = "spec.md"
	planArtifact  = "plan.md"
	tasksArtifact = "tasks.md"
)

// featureDirectoryField is the one member of .specify/feature.json
// (scripts/python/common.py read_feature_json_feature_directory).
const featureDirectoryField = "feature_directory"

// Task execution value Hive's task list uses for every Spec Kit task: the
// SDD workflow hands every checkbox task to the coding agent.
const executionAgentSuitable = "agent_suitable"

// featureDir resolves the feature directory named artifact inside dir:
// the active feature feature.json names, when its basename matches, then the
// specs/ entries whose name is the artifact or ends in "-<artifact>". The
// newest match wins, mirroring how the spektacular runner picks the newest
// timestamped artifact id.
func featureDir(dir, artifact string) (string, error) {
	dir = strings.TrimSpace(dir)
	artifact = strings.TrimSpace(artifact)
	if dir == "" {
		return "", &planengine.ContractError{Kind: KindSpec, Reason: "empty work dir"}
	}
	if artifact == "" {
		return "", &planengine.ContractError{Kind: KindSpec, Reason: "empty artifact name"}
	}
	type candidate struct {
		path string
		when int64
	}
	var matches []candidate
	if active, ok := activeFeatureDir(dir); ok && featureMatches(filepath.Base(active), artifact) {
		return active, nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, specsDir))
	if err != nil {
		return "", &planengine.NotFoundError{Kind: KindSpec, Name: artifact, Message: fmt.Sprintf("no %s directory to resolve %q in", specsDir, artifact)}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if !featureMatches(e.Name(), artifact) {
			continue
		}
		info, infoErr := e.Info()
		var when int64
		if infoErr == nil {
			when = info.ModTime().UnixNano()
		}
		matches = append(matches, candidate{path: filepath.Join(specsDir, e.Name()), when: when})
	}
	if len(matches) == 0 {
		return "", &planengine.NotFoundError{Kind: KindSpec, Name: artifact, Message: "no matching feature directory found"}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].when != matches[j].when {
			return matches[i].when > matches[j].when
		}
		return matches[i].path > matches[j].path
	})
	return matches[0].path, nil
}

// featureMatches accepts a feature directory name for a run slug: the bare
// slug plus Spec Kit's two directory schemes, sequential (`001-<slug>`) and
// timestamped (`20260102150405-<slug>`).
func featureMatches(name, slug string) bool {
	name = strings.TrimSpace(name)
	return name == slug || strings.HasSuffix(name, "-"+slug)
}

// activeFeatureDir returns the feature directory .specify/feature.json
// names, relative to dir, when one is recorded and exists.
func activeFeatureDir(dir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, specifyDir, featureJSON))
	if err != nil {
		return "", false
	}
	// The file holds exactly one documented member; anything else fails the
	// decode and leaves no active feature.
	var state struct {
		FeatureDirectory string `json:"feature_directory"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return "", false
	}
	feature := strings.TrimSpace(state.FeatureDirectory)
	if feature == "" {
		return "", false
	}
	if !filepath.IsAbs(feature) {
		feature = filepath.Join(dir, feature)
	}
	if info, err := os.Stat(feature); err != nil || !info.IsDir() {
		return "", false
	}
	if abs, err := filepath.Abs(feature); err == nil {
		feature = abs
	}
	rel, err := filepath.Rel(dir, feature)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", false
	}
	return rel, true
}

// Status returns the document status of the artifact the lease's kind maps
// to in dir's Spec Kit project: spec.md for the spec stage, tasks.md for the
// plan stage. A feature directory that does not exist is a NotFoundError; a
// mapped artifact that does not exist yet is draft, not missing, because
// Spec Kit reports no lifecycle beyond presence.
func Status(dir, kind, artifact string) (planengine.ArtifactStatus, error) {
	if err := validateKind(kind); err != nil {
		return planengine.ArtifactStatus{}, err
	}
	feature, err := featureDir(dir, artifact)
	if err != nil {
		return planengine.ArtifactStatus{}, err
	}
	name := filepath.Base(feature)
	file := specArtifact
	step := "/speckit.specify"
	if kind == KindPlan {
		file = tasksArtifact
		step = "/speckit.tasks"
	}
	st := planengine.ArtifactStatus{Kind: kind, Name: name, ArtifactID: name}
	if _, err := os.Stat(filepath.Join(dir, feature, file)); err == nil {
		st.DocumentStatus = planengine.DocumentFinal
		return st, nil
	}
	st.DocumentStatus = planengine.DocumentDraft
	st.CurrentStep = step
	return st, nil
}

// ResolveArtifact returns the Spec Kit feature name for a run slug: the
// active feature's basename when it matches, otherwise the newest specs/
// directory matching the slug.
func ResolveArtifact(dir, kind, slug string) (string, error) {
	if err := validateKind(kind); err != nil {
		return "", err
	}
	feature, err := featureDir(dir, slug)
	if err != nil {
		return "", err
	}
	return filepath.Base(feature), nil
}

// ExportPlan parses the checkbox task list of a final feature's tasks.md
// into Hive's structured plan. Dependencies come only from the "(depends on
// T1, T2)" annotations the tasks template documents; unannotated tasks carry
// no edges, and the [P] parallel marker means no edge by definition.
func ExportPlan(dir, artifact string) (planengine.Plan, error) {
	feature, err := featureDir(dir, artifact)
	if err != nil {
		return planengine.Plan{}, err
	}
	name := filepath.Base(feature)
	tasksPath := filepath.Join(dir, feature, tasksArtifact)
	if _, err := os.Stat(tasksPath); err != nil {
		return planengine.Plan{}, &planengine.ContractError{
			Kind: KindPlan, Name: name,
			Reason: "tasks.md does not exist when its task list was read",
		}
	}
	raw, err := os.ReadFile(tasksPath)
	if err != nil {
		return planengine.Plan{}, &planengine.ContractError{Kind: KindPlan, Name: name, Reason: "tasks.md cannot be read", Err: err}
	}
	tasks, parseErr := ParseTasksMarkdown(raw)
	if parseErr != nil {
		return planengine.Plan{}, &planengine.ContractError{Kind: KindPlan, Name: name, Reason: "tasks.md cannot be parsed", Err: parseErr}
	}
	return planengine.Plan{Kind: KindPlan, Name: name, Tasks: tasks}, nil
}

// ReadSpec returns the body of a final feature's spec.md with Spec Kit's
// frontmatter stripped, for the checkpoint summary.
func ReadSpec(dir, artifact string) (string, error) {
	feature, err := featureDir(dir, artifact)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(dir, feature, specArtifact))
	if err != nil {
		return "", &planengine.ContractError{Kind: KindSpec, Name: filepath.Base(feature), Reason: "spec.md cannot be read", Err: err}
	}
	return string(stripFrontmatter(raw)), nil
}

// taskLine matches one tracked checkbox task of Spec Kit's tasks.md
// (templates/tasks-template.md): `- [ ] T001 [P] [US1] Description`, with
// the checkbox state and the task id both optional in the template's
// examples.
var taskLine = regexp.MustCompile(`^\s*[-*]\s+\[([ xX])\]\s*(?:\b([A-Za-z]?[0-9]{1,6})\b[.:]?\s+)?(.+?)\s*$`)

// dependsOnNote matches the dependency annotation the tasks template
// documents: "(depends on T012, T013)".
var dependsOnNote = regexp.MustCompile(`(?i)\(depends on ([^)]+)\)`)

// parallelMarker is the [P] marker the tasks template documents for tasks
// that may run in parallel.
const parallelMarker = "[P]"

// ParseTasksMarkdown parses Spec Kit's documented checkbox task format into
// Hive's task list. It intentionally accepts only tracked checkbox lines, so
// the template's prose, headings and checkpoints never become implement
// work.
func ParseTasksMarkdown(data []byte) ([]planengine.PlanTask, error) {
	var tasks []planengine.PlanTask
	for _, line := range strings.Split(string(stripFrontmatter(data)), "\n") {
		m := taskLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(m[3])
		if title == "" {
			continue
		}
		ref := strings.TrimSpace(m[2])
		if ref == "" {
			ref = fmt.Sprintf("T%d", len(tasks)+1)
		}
		title = strings.TrimSpace(strings.TrimPrefix(title, parallelMarker))
		var depends []string
		if note := dependsOnNote.FindStringSubmatch(title); note != nil {
			for _, part := range strings.Split(note[1], ",") {
				if dep := strings.TrimSpace(part); dep != "" {
					depends = append(depends, dep)
				}
			}
		}
		tasks = append(tasks, planengine.PlanTask{
			ID: ref, Ref: ref, Title: title, DependsOn: depends, Execution: executionAgentSuitable,
		})
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("tasks.md carries no tracked checkbox tasks")
	}
	return tasks, nil
}

// stripFrontmatter removes a leading YAML frontmatter block, which Spec Kit's
// templates write on every artifact.
func stripFrontmatter(data []byte) []byte {
	text := string(data)
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return data
	}
	lines := strings.SplitAfter(text, "\n")
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return []byte(strings.Join(lines[i+1:], ""))
		}
	}
	return data
}

func validateKind(kind string) error {
	switch kind {
	case KindSpec, KindPlan:
		return nil
	}
	return &planengine.ContractError{Kind: kind, Reason: "unsupported artifact kind"}
}
