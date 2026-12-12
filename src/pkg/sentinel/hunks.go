package sentinel

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/intent"
)

// Hunk-aware sensitive_path (hivecommons/hive#22233).
//
// sensitive_path is path-granular: any change to a sensitive path alerts.
// For two path kinds the risk the path rule exists to catch lives in
// specific parts of the file, so a change that touches only the other parts
// is not flagged:
//
//   - package.json: only a change inside the top-level "scripts" block to an
//     entry that is not a lifecycle hook and does not fetch or run remote
//     content is benign. Dependencies, overrides, resolutions and every other
//     field stay alerting.
//   - .github/workflows/*.yml: only a change under jobs that touches no
//     permissions, secrets, triggers, uses/with, runners, containers,
//     services, environments, env or network egress is benign, plus YAML
//     comments and concurrency blocks (top-level or job-level) anywhere.
//
// Anything the classifier cannot read with confidence (an added, removed or
// renamed file, a missing or truncated patch, a hunk whose structure is not
// visible) stays path-granular. Every doubt resolves toward alerting. The
// behavior rules (permission_escalation, secret_exposure, ci_gate_weakening,
// remote_code_execution, ...) still inspect the same lines independently.

// hunkLine is one line of a unified-diff hunk: op is ' ', '+' or '-'.
type hunkLine struct {
	op   byte
	text string
}

// hunk is one "@@" section; section is the text git printed after the
// closing "@@" (the funcname context, for YAML the nearest top-level key
// above the hunk).
type hunk struct {
	section string
	lines   []hunkLine
}

var hunkHeaderRE = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@ ?(.*)$`)

// parseHunks splits a unified diff into hunks and verifies each hunk's line
// counts against its header. ok is false for an empty patch, a patch with no
// hunk, unexpected text before the first hunk, or a count mismatch
// (truncated patch).
func parseHunks(patch string) (hunks []hunk, ok bool) {
	if strings.TrimSpace(patch) == "" {
		return nil, false
	}
	var cur *hunk
	var wantOld, wantNew, gotOld, gotNew int
	closeHunk := func() bool {
		if cur == nil {
			return true
		}
		if gotOld != wantOld || gotNew != wantNew {
			return false
		}
		hunks = append(hunks, *cur)
		return true
	}
	lines := strings.Split(strings.TrimRight(patch, "\n"), "\n")
	for _, raw := range lines {
		if strings.HasPrefix(raw, "@@") {
			if !closeHunk() {
				return nil, false
			}
			m := hunkHeaderRE.FindStringSubmatch(raw)
			if m == nil {
				return nil, false
			}
			wantOld, wantNew = hunkCount(m[1]), hunkCount(m[2])
			gotOld, gotNew = 0, 0
			cur = &hunk{section: m[3]}
			continue
		}
		if cur == nil {
			if strings.HasPrefix(raw, "--- ") || strings.HasPrefix(raw, "+++ ") ||
				strings.HasPrefix(raw, "diff ") || strings.HasPrefix(raw, "index ") {
				continue
			}
			return nil, false
		}
		if strings.HasPrefix(raw, `\`) { // "\ No newline at end of file"
			continue
		}
		op := byte(' ')
		text := raw
		if raw != "" {
			op, text = raw[0], raw[1:]
		}
		switch op {
		case ' ':
			gotOld++
			gotNew++
		case '-':
			gotOld++
		case '+':
			gotNew++
		default:
			return nil, false
		}
		cur.lines = append(cur.lines, hunkLine{op: op, text: text})
	}
	if cur == nil || !closeHunk() {
		return nil, false
	}
	return hunks, true
}

func hunkCount(s string) int {
	if s == "" {
		return 1
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// sensitiveChangeIsBenign reports whether a change to a sensitive path f can
// be shown, hunk by hunk, to leave the risky parts of the file untouched. It
// returns false for every file kind it does not classify and for anything
// ambiguous, so sensitive_path keeps alerting on it.
func sensitiveChangeIsBenign(f File) bool {
	if f.Status != "modified" {
		return false
	}
	var classify func(hunk) bool
	switch {
	case path.Base(f.Path) == "package.json":
		classify = packageJSONHunkIsBenign
	case isWorkflowFile(f.Path):
		classify = workflowHunkIsBenign
	default:
		return false
	}
	hunks, ok := parseHunks(f.Patch)
	if !ok {
		return false
	}
	for _, h := range hunks {
		if !classify(h) {
			return false
		}
	}
	return true
}

var workflowFilePaths = []string{".github/workflows/**", "**/.github/workflows/**"}

func isWorkflowFile(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return (ext == ".yml" || ext == ".yaml") && intent.PathMatchesAny(p, workflowFilePaths)
}

// --- package.json ---

var (
	jsonOpenerRE = regexp.MustCompile(`^(\s*)"((?:[^"\\]|\\.)*)"\s*:\s*[\{\[]\s*$`)
	jsonCloserRE = regexp.MustCompile(`^(\s*)[\}\]]\s*,?\s*$`)
	jsonEntryRE  = regexp.MustCompile(`^(\s*)"((?:[^"\\]|\\.)*)"\s*:\s*"((?:[^"\\]|\\.)*)"\s*,?\s*$`)
	// riskyScriptRE matches a script body that fetches or runs remote
	// content (including npx of a URL or git spec), installs packages, or
	// hides what it runs.
	riskyScriptRE = regexp.MustCompile(`(?i)\b(curl|wget|fetch|iwr|irm|invoke-webrequest|invoke-restmethod|invoke-expression|iex|nc|ncat|socat|ssh|scp|eval|base64|certutil|bitsadmin)\b|https?://|git\+|github:|gitlab:|bitbucket:|\|\s*(sudo\s+)?(ba|z|da|k|c|tc)?sh\b|\b(ba|z|da|k)?sh\s+-c\b|\bnode\s+(-e|--eval|-p|--print)\b|\bpython[23]?\s+-c\b|\bperl\s+-e\b|\b(npm|pnpm|yarn|bun)\s+(i|install|add|ci|exec|dlx|x)\b|\bsudo\b|/dev/tcp/|\$\(|<\(|` + "`")
)

// lifecycleScripts are npm/yarn/pnpm script names run implicitly by
// install, publish, pack or version, so editing them runs code on every
// consumer or release machine.
var lifecycleScripts = map[string]bool{
	"preinstall": true, "install": true, "postinstall": true,
	"preuninstall": true, "uninstall": true, "postuninstall": true,
	"prepublish": true, "preprepare": true, "prepare": true, "postprepare": true,
	"prepublishonly": true, "publish": true, "postpublish": true,
	"prepack": true, "pack": true, "postpack": true,
	"preversion": true, "version": true, "postversion": true,
	"dependencies": true, "preshrinkwrap": true, "shrinkwrap": true, "postshrinkwrap": true,
	"pnpm:devpreinstall": true,
}

type jsonFrame struct {
	name   string
	indent string
}

// packageJSONHunkIsBenign accepts a hunk only when every changed line is a
// plain "name": "command" entry directly inside a top-level "scripts" block
// whose opening line is visible in the hunk's context, the name is not a
// lifecycle hook and the command does not fetch or execute remote content.
// Top level is recognised by npm's default two-space or single-tab indent;
// any other layout stays path-granular.
func packageJSONHunkIsBenign(h hunk) bool {
	var stack []jsonFrame
	changed := false
	for _, l := range h.lines {
		if l.op == ' ' {
			if m := jsonOpenerRE.FindStringSubmatch(l.text); m != nil {
				stack = append(stack, jsonFrame{name: m[2], indent: m[1]})
				continue
			}
			if m := jsonCloserRE.FindStringSubmatch(l.text); m != nil && len(stack) > 0 {
				if stack[len(stack)-1].indent != m[1] {
					return false
				}
				stack = stack[:len(stack)-1]
			}
			continue
		}
		changed = true
		if strings.TrimSpace(l.text) == "" {
			continue
		}
		if len(stack) == 0 {
			return false
		}
		top := stack[len(stack)-1]
		if top.name != "scripts" || (top.indent != "  " && top.indent != "\t") {
			return false
		}
		m := jsonEntryRE.FindStringSubmatch(l.text)
		if m == nil || len(m[1]) <= len(top.indent) || !strings.HasPrefix(m[1], top.indent) {
			return false
		}
		name, body := m[2], m[3]
		if strings.Contains(name, `\`) || strings.Contains(body, `\u`) || strings.Contains(body, `\x`) {
			return false
		}
		if isLifecycleScript(name) || riskyScriptRE.MatchString(body) {
			return false
		}
	}
	return changed
}

func isLifecycleScript(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	return lifecycleScripts[n] || strings.Contains(n, "install") || strings.HasPrefix(n, "prepublish")
}

// --- GitHub Actions workflows ---

var (
	yamlKeyRE = regexp.MustCompile(`^(\s*)(?:-\s+)?["']?([A-Za-z0-9_.-]+)["']?\s*:(?:\s|$)`)
	// riskyWorkflowLineRE matches a changed workflow line that touches
	// triggers, permissions, credentials, actions, runners or egress,
	// whichever key it sits under.
	riskyWorkflowLineRE = regexp.MustCompile(`(?i)` + riskyWorkflowEventPattern + `|` + riskyWorkflowPattern)
	// riskyConcurrencyLineRE is riskyWorkflowLineRE without the event
	// tokens: a concurrency group or condition routinely reads
	// github.event.pull_request.number or compares github.event_name to
	// 'pull_request', and concurrency can only cancel or queue runs.
	riskyConcurrencyLineRE = regexp.MustCompile(`(?i)` + riskyWorkflowPattern)
)

const (
	riskyWorkflowEventPattern = `github\.event\.|pull_request`
	riskyWorkflowPattern      = `\bsecrets\b|\bpermissions\b|\bid-token\b|github\.token|GITHUB_TOKEN|ACTIONS_[A-Z_]*(TOKEN|URL)|GITHUB_ENV|GITHUB_PATH|pull_request_target|workflow_run|workflow_call|workflow_dispatch|repository_dispatch|issue_comment|\buses\s*:|\bruns-on\b|\bcontainer\s*:|\bservices\s*:|\benvironment\s*:|\bimage\s*:|\bcredentials\b|https?://|\b(curl|wget|nc|ncat|socat|ssh|scp|rsync|ftp|tftp|telnet)\b|/dev/tcp/|<<\s*:|:\s*[&*][A-Za-z0-9_-]+\s*$|^\s*-\s+\*[A-Za-z0-9_-]+\s*$`
)

// riskyWorkflowKeys are keys whose whole subtree is part of the attack
// surface the sensitive_path rule exists for.
var riskyWorkflowKeys = map[string]bool{
	"on": true, "permissions": true, "env": true, "secrets": true,
	"uses": true, "with": true, "runs-on": true, "container": true,
	"services": true, "environment": true,
}

// workflowAnchorKeys prove a line sits inside job steps: steps only exists
// under jobs.<id>, and run holds the step's shell script.
var workflowAnchorKeys = map[string]bool{"steps": true, "run": true}

// workflowHunkIsBenign accepts a hunk only when every changed line is a
// comment outside any risky block (workflowCommentIsBenign), a line of a
// concurrency block (workflowConcurrencyLineIsBenign), or sits under the
// top-level jobs key, carries no risky token, and has no risky key among
// its visible ancestors. The top-level section comes from the
// last column-0 key seen in the hunk on the same side, else from the hunk
// header git prints (the nearest column-0 line above the hunk). A key line
// must resolve its ancestry to steps/run or to column 0 inside the hunk; a
// line that is not a key (block-scalar content such as a run script) may
// rest on the section alone.
func workflowHunkIsBenign(h hunk) bool {
	headerSection := ""
	if m := yamlKeyRE.FindStringSubmatch(h.section); m != nil && m[1] == "" {
		headerSection = m[2]
	}
	changed := false
	for i, l := range h.lines {
		if strings.ContainsRune(leadingSpace(l.text), '\t') {
			return false
		}
		if l.op == ' ' {
			continue
		}
		changed = true
		trimmed := strings.TrimSpace(l.text)
		if trimmed == "" {
			continue
		}
		if workflowCommentIsBenign(h.lines, i, headerSection) || workflowConcurrencyLineIsBenign(h.lines, i, headerSection) {
			continue
		}
		if riskyWorkflowLineRE.MatchString(l.text) {
			return false
		}
		own := yamlKeyRE.FindStringSubmatch(l.text)
		if own != nil && riskyWorkflowKeys[strings.ToLower(own[2])] {
			return false
		}
		indent := len(leadingSpace(l.text))
		if indent == 0 && !strings.HasPrefix(trimmed, "#") {
			return false
		}
		section, resolved, risky := workflowAncestry(h.lines, i, l.op, indent)
		if risky {
			return false
		}
		if section == "" {
			section = headerSection
		}
		if section != "jobs" {
			return false
		}
		if own != nil && !resolved {
			return false
		}
	}
	return changed
}

// workflowAncestry walks back from line i over lines visible on the same
// side of the diff and returns the column-0 section it reached (empty when
// the hunk starts first), whether the ancestry resolved to a steps/run
// anchor or to column 0, and whether any visible ancestor is a risky key.
func workflowAncestry(lines []hunkLine, i int, op byte, indent int) (section string, resolved, risky bool) {
	threshold := indent
	for j := i - 1; j >= 0; j-- {
		l := lines[j]
		if l.op != ' ' && l.op != op {
			continue
		}
		t := strings.TrimSpace(l.text)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		ind := len(leadingSpace(l.text))
		if ind >= threshold {
			continue
		}
		threshold = ind
		m := yamlKeyRE.FindStringSubmatch(l.text)
		if m == nil {
			if ind == 0 {
				return "", false, true
			}
			continue
		}
		key := strings.ToLower(m[2])
		if ind == 0 {
			return key, true, riskyWorkflowKeys[key]
		}
		if riskyWorkflowKeys[key] {
			return "", false, true
		}
		if workflowAnchorKeys[key] {
			resolved = true
		}
	}
	return "", resolved, false
}

// workflowCommentIsBenign accepts a changed comment line (hivecommons/hive#23064).
// A column-0 "#" line is always a YAML comment. An indented one may be the
// content of a block scalar (a run script, an env value), so it is accepted
// only when neither its visible ancestors nor the section it rests on is a
// risky key. A line carrying "${{" is never accepted here: inside a run
// script Actions expands the expression even on a shell comment line.
func workflowCommentIsBenign(lines []hunkLine, i int, headerSection string) bool {
	l := lines[i]
	trimmed := strings.TrimSpace(l.text)
	if !strings.HasPrefix(trimmed, "#") || strings.Contains(trimmed, "${{") {
		return false
	}
	indent := len(leadingSpace(l.text))
	if indent == 0 {
		return true
	}
	section, _, risky := workflowAncestry(lines, i, l.op, indent)
	if risky {
		return false
	}
	if section == "" {
		section = headerSection
	}
	return section != "" && !riskyWorkflowKeys[section]
}

// concurrencyKeys are the keys a concurrency block may hold.
var concurrencyKeys = map[string]bool{"concurrency": true, "group": true, "cancel-in-progress": true}

// workflowConcurrencyLineIsBenign accepts a changed line that is a
// concurrency key, top-level or jobs.<id>.concurrency, or a group or
// cancel-in-progress key directly inside one (hivecommons/hive#23064).
// Concurrency expressions cannot read secrets and never run a step; the
// worst a bad one does is cancel or queue runs, and a cancelled required
// check blocks the merge. The block's placement must be visible in the hunk
// (or, for a job-level block whose job id is at indent 2, rest on a jobs
// hunk header), and the line must carry no secrets, command substitution,
// URL or other risky token.
func workflowConcurrencyLineIsBenign(lines []hunkLine, i int, headerSection string) bool {
	l := lines[i]
	if strings.HasPrefix(strings.TrimSpace(l.text), "-") {
		return false
	}
	own := yamlKeyRE.FindStringSubmatch(l.text)
	if own == nil {
		return false
	}
	key := strings.ToLower(own[2])
	if !concurrencyKeys[key] {
		return false
	}
	lower := strings.ToLower(l.text)
	for _, bad := range []string{"secrets", "$(", "`", "https://", "http://"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	if riskyConcurrencyLineRE.MatchString(l.text) {
		return false
	}
	ancestors := yamlAncestors(lines, i, l.op, len(leadingSpace(l.text)))
	nodeIndent := len(leadingSpace(l.text))
	if key != "concurrency" {
		if len(ancestors) == 0 || ancestors[0].key != "concurrency" || ancestors[0].item {
			return false
		}
		nodeIndent = ancestors[0].indent
		ancestors = ancestors[1:]
	}
	if nodeIndent == 0 {
		return true
	}
	if len(ancestors) == 0 {
		return false
	}
	job := ancestors[0]
	if job.key == "" || job.item || job.indent == 0 || riskyWorkflowKeys[job.key] {
		return false
	}
	switch len(ancestors) {
	case 1:
		return job.indent == 2 && headerSection == "jobs"
	case 2:
		top := ancestors[1]
		return top.indent == 0 && top.key == "jobs" && !top.item
	}
	return false
}

// yamlAncestor is one visible ancestor line: key is lower-cased and empty
// when the line is not a key; item marks a "- " sequence entry.
type yamlAncestor struct {
	key    string
	indent int
	item   bool
}

// yamlAncestors walks back from line i over lines visible on the same side
// of the diff and returns its ancestors, nearest first, ending at column 0
// or where the hunk starts.
func yamlAncestors(lines []hunkLine, i int, op byte, indent int) []yamlAncestor {
	var out []yamlAncestor
	threshold := indent
	for j := i - 1; j >= 0 && threshold > 0; j-- {
		l := lines[j]
		if l.op != ' ' && l.op != op {
			continue
		}
		t := strings.TrimSpace(l.text)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		ind := len(leadingSpace(l.text))
		if ind >= threshold {
			continue
		}
		threshold = ind
		a := yamlAncestor{indent: ind, item: strings.HasPrefix(t, "-")}
		if m := yamlKeyRE.FindStringSubmatch(l.text); m != nil {
			a.key = strings.ToLower(m[2])
		}
		out = append(out, a)
	}
	return out
}

func leadingSpace(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, " \t"))]
}
