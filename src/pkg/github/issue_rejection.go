package github

import (
	"context"
	"regexp"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// issueRejectionWindow bounds how long a not-planned closure suppresses
// re-filing. Mirrors advisory's refClosedWindow reasoning: the observed
// re-file loop cycles in ~24h, so 30 days is deep coverage for the failure
// mode, while a rejection from a different era eventually stops gating —
// the codebase, and the maintainer's reasoning, may both have moved on.
const issueRejectionWindow = 30 * 24 * time.Hour

// issueRejectionMaxPages bounds the closed-issue scan, same budget as
// scanOpenIssues: agent-filed issues are recent by construction, and
// the scan additionally early-exits at the window boundary (sorted by
// updated desc, and closed_at ≤ updated_at, so past-window updated means
// past-window closed for everything after it).
const issueRejectionMaxPages = 3

// rejectedStateReasons are the GitHub state_reason values that count as a
// maintainer rejecting a finding. "completed" is deliberately absent — see
// the file comment.
var rejectedStateReasons = map[string]bool{
	"not_planned": true,
	"duplicate":   true,
}

// fileRefTokenPattern matches a file-path-like token: path characters ending
// in a dot-extension that starts with a letter, optionally followed by one or
// more :NN line/column suffixes ("client.py", "pkg/advisory/evidence.go:53",
// "a.go:1:2"). The letter-first extension keeps numeric-tailed version
// strings ("v4.23.3") out; it does NOT keep "3.x" or a dotted attribute
// chain out, which is what looksLikeFileRef below is for (#6674).
var fileRefTokenPattern = regexp.MustCompile(`[A-Za-z0-9_][A-Za-z0-9_./-]*\.[A-Za-z][A-Za-z0-9_]*(?::[0-9]+)*`)

// urlPattern strips URLs before token extraction so "peps.python.org/pep-0758"
// inside a link never becomes a "file". Bare schemeless domains are handled by
// domainExtensions below.
var urlPattern = regexp.MustCompile(`https?://[^\s)\]>"']+`)

// lineSuffixPattern strips trailing :NN(:NN...) line/column references so
// "client.py:290" and "client.py:321" — the same site renumbered by unrelated
// commits, exactly the drift observed live — normalize to the same key.
var lineSuffixPattern = regexp.MustCompile(`(:[0-9]+)+$`)

// domainExtensions are dot-suffixes that make a token a hostname rather than a
// file, checked before every other rule so a schemeless "peps.python.org" or
// "example.com/pkg/thing.go" is never mistaken for a path.
var domainExtensions = map[string]bool{
	"com": true, "org": true, "net": true, "io": true,
	"dev": true, "edu": true, "gov": true,
}

// sourceExtensions are the dot-suffixes that make a SLASHLESS token a file
// (#6674). A token containing "/" is a path on its face and needs no
// allowlist; a bare "client.py" does, because "ast.parse" and "3.x" are
// shaped identically and are the tokens that defeated the gate in practice.
//
// A miss here drops a real basename — which is safe in the direction that
// matters: the fuller path almost always appears alongside it in the same
// finding, and if it does not, the set shrinks on BOTH sides equally or the
// gate simply fails toward filing, which is this file's standing posture.
var sourceExtensions = map[string]bool{
	"go": true, "py": true, "pyi": true, "js": true, "mjs": true, "cjs": true,
	"ts": true, "tsx": true, "jsx": true, "rs": true, "java": true, "kt": true,
	"rb": true, "php": true, "c": true, "h": true, "cc": true, "cpp": true,
	"hpp": true, "cs": true, "swift": true, "sh": true, "bash": true,
	"zsh": true, "ps1": true, "bat": true,
	"yml": true, "yaml": true, "json": true, "toml": true, "ini": true,
	"cfg": true, "conf": true, "properties": true, "env": true,
	"md": true, "rst": true, "txt": true, "adoc": true,
	"html": true, "htm": true, "css": true, "scss": true, "less": true,
	"sql": true, "proto": true, "tf": true, "tfvars": true, "gradle": true,
	"mk": true, "cmake": true, "lock": true, "sum": true, "mod": true,
	"service": true, "container": true, "dockerfile": true,
	"containerfile": true, "gitignore": true, "gitattributes": true,
	"editorconfig": true, "csv": true, "tsv": true, "xml": true, "svg": true,
}

// looksLikeFileRef reports whether an extracted token actually names a file.
// Two ways to qualify, neither of which a rewording producer controls: the
// token contains a path separator, or its extension is a known source
// extension. Everything else — dotted attribute chains ("ast.parse",
// "py_compile.compile"), dotted module paths ("custom_components.sensi"),
// version strings ("3.x") — is prose, and prose is exactly what changes
// between two filings of the same finding.
func looksLikeFileRef(tok string) bool {
	dot := strings.LastIndex(tok, ".")
	if dot < 0 {
		return false
	}
	if domainExtensions[strings.ToLower(tok[dot+1:])] {
		return false
	}
	if slash := strings.Index(tok, "/"); slash >= 0 {
		// "example.com/pkg/thing.go": the host, not a path in the repo.
		if hostDot := strings.LastIndex(tok[:slash], "."); hostDot >= 0 &&
			domainExtensions[strings.ToLower(tok[hostDot+1:slash])] {
			return false
		}
		return true
	}
	return sourceExtensions[strings.ToLower(tok[dot+1:])]
}

// foldBareBasenames drops a slashless token when a fuller path for the same
// file is already in the set, so "client.py" mentioned in a sentence and
// "custom_components/sensi/client.py" quoted in the evidence block count once
// (#6674). Whether a finding's prose happens to name the basename in passing
// is the producer's wording, not its subject; without this fold, one such
// sentence changes the set and defeats exact equality.
func foldBareBasenames(set map[string]bool) map[string]bool {
	paths := make([]string, 0, len(set))
	for tok := range set {
		if strings.Contains(tok, "/") {
			paths = append(paths, tok)
		}
	}
	out := make(map[string]bool, len(set))
	for tok := range set {
		if strings.Contains(tok, "/") {
			out[tok] = true
			continue
		}
		covered := false
		for _, p := range paths {
			if strings.HasSuffix(p, "/"+tok) {
				covered = true
				break
			}
		}
		if !covered {
			out[tok] = true
		}
	}
	return out
}

// generatedArtefactDirs are path segments under which nothing is a finding's
// subject: compiled bundles, coverage output and vendored dependencies. Every
// coverage finding on a bundled GitHub Action cites `dist/index.js`, and every
// one of them cites `coverage/lcov.info`, so sharing such a path says nothing
// about sharing a root cause — one coverage tracker became the sink for 41
// unrelated findings that way (cncf/prow-github-actions#466, #12733).
//
// `build/`, `out/` and `target/` are deliberately absent: in many repos
// `build/` holds the build SCRIPTS (dakota's build/esp.sh), which are source.
// Their generated contents are caught by generatedArtefactSuffixes instead.
var generatedArtefactDirs = map[string]bool{
	"dist": true, "node_modules": true, "vendor": true, "__pycache__": true,
	".next": true, ".nuxt": true,
}

// generatedArtefactBasenames are output files by name, wherever they sit.
var generatedArtefactBasenames = map[string]bool{
	"lcov.info": true, "coverage.out": true, "coverage.xml": true,
	"coverage.json": true, "coverage-final.json": true, "clover.xml": true,
	"cobertura.xml": true, "junit.xml": true,
	"package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true,
	"Cargo.lock": true, "go.sum": true, "poetry.lock": true, "Gemfile.lock": true,
	"composer.lock": true, "bun.lockb": true,
}

// generatedArtefactSuffixes are extensions only a build or a coverage run
// writes.
var generatedArtefactSuffixes = []string{".min.js", ".min.css", ".lcov", ".map", ".bundle.js", ".pb.go", ".pyc"}

// isGeneratedArtefactRef reports whether a cited path is a build artefact or
// generated output rather than a source file: anything under a
// generatedArtefactDirs segment or a `coverage*` directory, a known coverage
// or lock basename, or a generated extension. Such paths carry zero weight in
// citation-based dedupe — the same posture as ubiquitousFileRefs, applied at
// extraction so file-set equality, the component fold and the rejected-twin
// gate all ignore them.
func isGeneratedArtefactRef(p string) bool {
	lower := strings.ToLower(p)
	segments := strings.Split(lower, "/")
	for _, seg := range segments[:len(segments)-1] {
		if generatedArtefactDirs[seg] || strings.HasPrefix(seg, "coverage") {
			return true
		}
	}
	base := p[strings.LastIndex(p, "/")+1:]
	if generatedArtefactBasenames[base] || strings.HasPrefix(strings.ToLower(base), "lcov") {
		return true
	}
	for _, suf := range generatedArtefactSuffixes {
		if strings.HasSuffix(lower, suf) {
			return true
		}
	}
	return false
}

// issueFileRefSet extracts the normalized set of file paths a finding's text
// references. Generated artefacts (isGeneratedArtefactRef) are dropped: a
// finding that cites only `dist/index.js` has no citation evidence at all.
func issueFileRefSet(text string) map[string]bool {
	text = urlPattern.ReplaceAllString(text, " ")
	out := make(map[string]bool)
	for _, tok := range fileRefTokenPattern.FindAllString(text, -1) {
		tok = lineSuffixPattern.ReplaceAllString(tok, "")
		if !looksLikeFileRef(tok) || isGeneratedArtefactRef(tok) {
			continue
		}
		out[tok] = true
	}
	return foldBareBasenames(out)
}

// equalFileRefSets reports whether two non-empty file-reference sets are
// exactly equal. Empty on either side never matches: no evidence, no gate.
func equalFileRefSets(a, b map[string]bool) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// findRejectedTwin returns a recently closed, maintainer-rejected, App-bot-
// filed issue whose file-reference set exactly matches the pending request's,
// or nil. An error means the lookup could not tell; the caller files anyway.
// ignore, when positive, is a closed issue number that never counts as the
// twin (see CreateIssueRequest.IgnoreClosedTwin).
func (c *Client) findRejectedTwin(ctx context.Context, owner, repo, title, body string, ignore int) (*gh.Issue, error) {
	want := issueFileRefSet(title + "\n" + body)
	if len(want) == 0 {
		return nil, nil
	}
	for _, botLogin := range c.hiveBotLogins() {
		twin, err := c.findRejectedTwinBy(ctx, owner, repo, botLogin, want, ignore)
		if err != nil || twin != nil {
			return twin, err
		}
	}
	return nil, nil
}

func (c *Client) findRejectedTwinBy(ctx context.Context, owner, repo, botLogin string, want map[string]bool, ignore int) (*gh.Issue, error) {
	cutoff := time.Now().Add(-issueRejectionWindow)
	opts := &gh.IssueListByRepoOptions{
		State:       "closed",
		Creator:     botLogin,
		Sort:        "updated",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	for page := 1; page <= issueRejectionMaxPages; page++ {
		opts.ListOptions.Page = page
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		for _, is := range issues {
			if is.GetUpdatedAt().Time.Before(cutoff) {
				// Sorted by updated desc: everything after this is older, and
				// closed_at ≤ updated_at, so nothing further can qualify.
				return nil, nil
			}
			if is.IsPullRequest() || (ignore > 0 && is.GetNumber() == ignore) {
				continue
			}
			if !rejectedStateReasons[is.GetStateReason()] {
				continue
			}
			if is.GetClosedAt().Time.Before(cutoff) {
				continue
			}
			if equalFileRefSets(want, issueFileRefSet(is.GetTitle()+"\n"+is.GetBody())) {
				return is, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
	}
	return nil, nil
}

// IssuePrimaryFile predicts the file an issue's fix will mainly edit: the
// first non-ubiquitous, non-generated file path its text names, in text order
// (title first). It is the same primary-file rule the issue-filing dedup uses
// (primaryFileRef over issueFileRefSet), exported so the dispatcher can group
// same-file issues into one work package (hivecommons/hive#22364). Empty when
// the text names no file.
func IssuePrimaryFile(title, body string) string {
	text := title + "\n" + body
	return primaryFileRef(text, issueFileRefSet(text))
}
