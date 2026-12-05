package complexity

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Delta is the base-to-head change in cyclomatic complexity and static
// warnings over the Go files a pull request touches (hivecommons/hive#21516).
// It is recorded in the PR's review evidence bundle and shown in the
// reviewer and author kicks. Advisory only: nothing gates on it.
type Delta struct {
	// Threshold is the cyclomatic value above which a function counts as
	// over threshold.
	Threshold int `json:"threshold"`
	// Files is how many touched Go files were measured.
	Files int `json:"files"`
	// Truncated is true when the PR touched more Go files than were
	// measured.
	Truncated     bool `json:"truncated,omitempty"`
	BaseMaxCyclo  int  `json:"base_max_cyclomatic"`
	HeadMaxCyclo  int  `json:"head_max_cyclomatic"`
	MaxCycloDelta int  `json:"max_cyclomatic_delta"`
	// OverThresholdDelta is head minus base functions over Threshold.
	OverThresholdDelta int `json:"functions_over_threshold_delta"`
	// WarningsDelta is head minus base static-analysis findings in the
	// touched files; nil when no analyzer ran (static analysis is opt-in).
	WarningsDelta       *int           `json:"static_warnings_delta,omitempty"`
	WarningsDeltaByTool map[string]int `json:"static_warnings_delta_by_tool,omitempty"`
	// Crossed lists the head functions over Threshold that were at or under
	// it (or did not exist) at base.
	Crossed []Function `json:"crossed_threshold,omitempty"`
}

// TouchedGoFiles returns the non-test Go files among a diff's paths, sorted
// and deduplicated, skipping the directories Measure skips.
func TouchedGoFiles(paths []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		p = path.Clean(filepath.ToSlash(strings.TrimSpace(p)))
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || seen[p] {
			continue
		}
		skip := false
		for _, seg := range strings.Split(p, "/") {
			switch seg {
			case "vendor", "node_modules", "testdata", ".git", "..":
				skip = true
			}
		}
		if skip {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// MeasureFiles measures the functions of the named files (slash paths
// relative to root). A file that is missing (added or removed by the PR) or
// does not parse contributes nothing.
func MeasureFiles(root string, files []string) []Function {
	var funcs []Function
	fset := token.NewFileSet()
	for _, rel := range files {
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				funcs = append(funcs, Function{File: rel, Name: funcName(fn), Cyclo: Cyclomatic(fn)})
			}
		}
	}
	return funcs
}

// CountFindingsIn counts the file:line:col diagnostics in a tool's output
// whose file is one of files. Tools print paths relative to the module they
// ran in, so a diagnostic matches a touched path that ends with it.
func CountFindingsIn(out string, files []string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if CountFindings(line) == 0 {
			continue
		}
		file, _, _ := strings.Cut(line, ":")
		file = path.Clean(filepath.ToSlash(file))
		for _, t := range files {
			if t == file || strings.HasSuffix(t, "/"+file) || strings.HasSuffix(file, "/"+t) {
				n++
				break
			}
		}
	}
	return n
}

// ComputeDelta is ComputeRenamedDelta for a diff with no renames.
func ComputeDelta(ctx context.Context, baseDir, headDir string, touched []string, threshold int, analyzers []Analyzer) Delta {
	return ComputeRenamedDelta(ctx, baseDir, headDir, touched, nil, threshold, analyzers)
}

// ComputeRenamedDelta measures touched in baseDir and headDir and returns
// the change. renamedFrom maps a touched head path to its path at base; a
// path not in it is the same on both sides. Each analyzer runs over both trees and only its findings in the
// touched files count; a tool that is unavailable or fails on either side
// is left out, and WarningsDelta stays nil when none ran.
func ComputeRenamedDelta(ctx context.Context, baseDir, headDir string, touched []string, renamedFrom map[string]string, threshold int, analyzers []Analyzer) Delta {
	if threshold <= 0 {
		threshold = DefaultThreshold
	}
	d := Delta{Threshold: threshold, Files: len(touched)}
	baseFiles := make([]string, len(touched))
	headPath := map[string]string{}
	for i, p := range touched {
		baseFiles[i] = p
		if old := renamedFrom[p]; old != "" {
			baseFiles[i] = old
			headPath[old] = p
		}
	}
	base := MeasureFiles(baseDir, baseFiles)
	head := MeasureFiles(headDir, touched)
	baseCyclo := map[string]int{}
	for _, f := range base {
		if f.Cyclo > d.BaseMaxCyclo {
			d.BaseMaxCyclo = f.Cyclo
		}
		if f.Cyclo > threshold {
			d.OverThresholdDelta--
		}
		file := f.File
		if p, ok := headPath[file]; ok {
			file = p
		}
		key := file + "\x00" + f.Name
		if f.Cyclo > baseCyclo[key] {
			baseCyclo[key] = f.Cyclo
		}
	}
	for _, f := range head {
		if f.Cyclo > d.HeadMaxCyclo {
			d.HeadMaxCyclo = f.Cyclo
		}
		if f.Cyclo > threshold {
			d.OverThresholdDelta++
			if baseCyclo[f.File+"\x00"+f.Name] <= threshold {
				d.Crossed = append(d.Crossed, f)
			}
		}
	}
	d.MaxCycloDelta = d.HeadMaxCyclo - d.BaseMaxCyclo
	sort.Slice(d.Crossed, func(i, j int) bool {
		if d.Crossed[i].Cyclo != d.Crossed[j].Cyclo {
			return d.Crossed[i].Cyclo > d.Crossed[j].Cyclo
		}
		if d.Crossed[i].File != d.Crossed[j].File {
			return d.Crossed[i].File < d.Crossed[j].File
		}
		return d.Crossed[i].Name < d.Crossed[j].Name
	})
	if len(d.Crossed) > maxHotspots {
		d.Crossed = d.Crossed[:maxHotspots]
	}
	for _, a := range analyzers {
		if a.Run == nil || a.Tool == "" || len(touched) == 0 {
			continue
		}
		baseOut, err := a.Run(ctx, baseDir)
		if err != nil {
			continue
		}
		headOut, err := a.Run(ctx, headDir)
		if err != nil {
			continue
		}
		if d.WarningsDeltaByTool == nil {
			d.WarningsDeltaByTool = map[string]int{}
			d.WarningsDelta = new(int)
		}
		n := CountFindingsIn(headOut, touched) - CountFindingsIn(baseOut, baseFiles)
		d.WarningsDeltaByTool[a.Tool] += n
		*d.WarningsDelta += n
	}
	return d
}

// Section renders d as the advisory prompt section reviewer and author
// kicks carry. Empty when d is nil or measured no files.
func (d *Delta) Section() string {
	if d == nil || d.Files == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Complexity delta (advisory)\n\n")
	files := fmt.Sprintf("%d touched Go file", d.Files)
	if d.Files != 1 {
		files += "s"
	}
	if d.Truncated {
		files += " (truncated)"
	}
	fmt.Fprintf(&b, "Base vs head over %s, cyclomatic threshold %d. Advisory only: nothing blocks on it. Weigh it when you review or revise the change.\n\n", files, d.Threshold)
	fmt.Fprintf(&b, "- Max cyclomatic: %d -> %d (%+d)\n", d.BaseMaxCyclo, d.HeadMaxCyclo, d.MaxCycloDelta)
	fmt.Fprintf(&b, "- Functions over threshold: %+d\n", d.OverThresholdDelta)
	if d.WarningsDelta == nil {
		b.WriteString("- Static warnings: not measured (static analysis is off)\n")
	} else {
		tools := make([]string, 0, len(d.WarningsDeltaByTool))
		for tool, n := range d.WarningsDeltaByTool {
			tools = append(tools, fmt.Sprintf("%s %+d", tool, n))
		}
		sort.Strings(tools)
		fmt.Fprintf(&b, "- Static warnings: %+d (%s)\n", *d.WarningsDelta, strings.Join(tools, ", "))
	}
	for _, f := range d.Crossed {
		fmt.Fprintf(&b, "- Crossed the threshold: %s %s (cyclomatic %d)\n", f.File, f.Name, f.Cyclo)
	}
	return b.String()
}
