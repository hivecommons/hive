package automerge

import (
	"path"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/intent"
)

// A committed sample env file (`.env.example`, `.env.sample`,
// `.env.template`, `.env.dist`) matches the decision gate's `**/.env.*`
// glob, but it is documentation of the variables a deployment sets, not a
// credential: a pull request that only adds a comment to one waited at 085
// for a person on every new head (hivecommons/hive#28739, Danathar/tududi#951
// and #967). The gate therefore reads the diff of such a file: when every
// line it adds is free of a secret-looking value, the file does not by
// itself need a person. Anything it cannot read stays held: a missing patch
// (too large, binary), a rename from a real env file, or an added line that
// gives a sensitive-named variable a real value, carries a token-shaped word
// or a URL with a password.

// sampleEnvSuffixes are the last dot-segments of a sample env file name.
var sampleEnvSuffixes = map[string]bool{"example": true, "sample": true, "template": true, "dist": true}

// isSampleEnvFile reports whether name is a committed sample env file:
// `.env.example`, or one for an environment such as `.env.production.sample`.
func isSampleEnvFile(name string) bool {
	base := strings.ToLower(path.Base(strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))))
	if !strings.HasPrefix(base, ".env.") {
		return false
	}
	return sampleEnvSuffixes[base[strings.LastIndex(base, ".")+1:]]
}

var (
	// sampleEnvAssignRE reads `NAME=value`, `NAME: value` and `export NAME=value`.
	sampleEnvAssignRE = regexp.MustCompile(`^(?:export\s+)?["']?([A-Za-z_][A-Za-z0-9_.-]*)["']?\s*[=:]\s*(.*)$`)
	// sampleEnvSensitiveNameRE is a variable name whose value is a secret.
	sampleEnvSensitiveNameRE = regexp.MustCompile(`(?i)token|secret|passw|passwd|pwd|key|credential|auth|private|cookie|session|salt|dsn|signature|cert`)
	// sampleEnvPlaceholderRE is a value that stands in for one: empty, a
	// variable, an angle-bracket or obvious filler, a boolean, a number.
	sampleEnvPlaceholderRE = regexp.MustCompile(`(?i)^(?:|<[^>]*>|\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|\{\{[^}]*\}\}|x+|\*+|\.\.\.|…|-+|null|nil|none|true|false|yes|no|on|off|\d+|change[-_ ]?me.*|replace[-_ ]?me.*|your[-_ ].*|example.*|sample.*|placeholder.*|dummy.*|fake.*|todo.*|tbd|secret|password|token|redacted)$`)
	// sampleEnvTokenWordRE is a word that may be a key or token: long and,
	// unless it is an upper-case variable name, mixing letters and digits.
	sampleEnvTokenWordRE = regexp.MustCompile(`[A-Za-z0-9_+/-]{24,}`)
	// sampleEnvVarNameRE is an upper-case variable name such as S3_BUCKET_V2.
	sampleEnvVarNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	// sampleEnvKnownSecretRE is a well-known credential prefix or block.
	sampleEnvKnownSecretRE = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|sk-[A-Za-z0-9_-]{16,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})|-----BEGIN [A-Z ]*PRIVATE KEY`)
	// sampleEnvURLPasswordRE is a URL that carries a password.
	sampleEnvURLPasswordRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s:/@]+:([^\s/@]+)@`)
)

// sampleEnvLineHasSecret reports whether one added line of a sample env
// file carries a secret-looking value. A commented-out line counts the same
// as a live one: a pasted secret is a leak either way.
func sampleEnvLineHasSecret(line string) bool {
	line = strings.TrimSpace(line)
	if sampleEnvKnownSecretRE.MatchString(line) {
		return true
	}
	if m := sampleEnvURLPasswordRE.FindStringSubmatch(line); m != nil && !sampleEnvPlaceholderRE.MatchString(strings.Trim(m[1], `"'`)) {
		return true
	}
	for _, w := range sampleEnvTokenWordRE.FindAllString(line, -1) {
		if !sampleEnvVarNameRE.MatchString(w) && strings.ContainsAny(w, "0123456789") && strings.IndexFunc(w, isASCIILetter) >= 0 {
			return true
		}
	}
	body := strings.TrimSpace(strings.TrimLeft(line, "#;/ \t"))
	m := sampleEnvAssignRE.FindStringSubmatch(body)
	if m == nil || !sampleEnvSensitiveNameRE.MatchString(m[1]) {
		return false
	}
	value := strings.TrimSpace(m[2])
	if i := strings.Index(value, " #"); i >= 0 {
		value = strings.TrimSpace(value[:i])
	}
	value = strings.TrimRight(strings.Trim(value, `"'`), ",;")
	value = strings.Trim(value, `"'`)
	return !sampleEnvPlaceholderRE.MatchString(value)
}

func isASCIILetter(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }

// sampleEnvChangeHasNoSecret reports whether f is a sample env file whose
// diff the gate can read and whose added lines carry no secret-looking
// value. A rename keeps the gate when the old name is not a sample file.
func sampleEnvChangeHasNoSecret(f intent.ChangedFile) bool {
	if !isSampleEnvFile(f.Filename) {
		return false
	}
	if prev := strings.TrimSpace(f.PreviousFilename); prev != "" && !isSampleEnvFile(prev) {
		return false
	}
	if strings.TrimSpace(f.Patch) == "" {
		// No diff to read: only a deletion is known to add nothing.
		return strings.EqualFold(f.Status, "removed")
	}
	for _, line := range strings.Split(f.Patch, "\n") {
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		if sampleEnvLineHasSecret(line[1:]) {
			return false
		}
	}
	return true
}

// withoutSecretFreeSampleEnvFiles drops from files the sample env files
// whose change carries no secret, so they alone never need a decision.
func withoutSecretFreeSampleEnvFiles(files []intent.ChangedFile) []intent.ChangedFile {
	out := make([]intent.ChangedFile, 0, len(files))
	for _, f := range files {
		if sampleEnvChangeHasNoSecret(f) {
			continue
		}
		out = append(out, f)
	}
	return out
}
