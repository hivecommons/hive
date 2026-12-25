package config

import "strings"

// checkedContributeModelVendors are the vendors whose model lists hive keeps
// current. Only their names can be judged; any other vendor's name is shown as
// the owner wrote it.
var checkedContributeModelVendors = []string{"claude-", "gpt-", "gemini-"}

var (
	// knownContributeModels holds the contributeModelKey of every registered id.
	knownContributeModels []string
	// knownContributeModelLines holds the contributeModelLine of every one.
	knownContributeModelLines = map[string]bool{}
)

// RegisterKnownContributeModels adds model ids that exist, so a /regex/
// allowlist entry that also accepts future versions is not listed to
// contributors as models nobody can use yet. It changes the listed names only,
// never admission. Call it from an init function: it is not safe to call while
// the lists are read.
func RegisterKnownContributeModels(ids ...string) {
	for _, id := range ids {
		key := contributeModelKey(id)
		line, ok := contributeModelLine(key)
		if !ok {
			continue
		}
		knownContributeModels = append(knownContributeModels, key)
		knownContributeModelLines[line] = true
	}
}

// contributeModelKey reduces a model id to the form ids are compared in: no
// provider prefix, lower case, and "-" for every separator, so
// anthropic/claude-sonnet-5.5 and claude-sonnet-5-5 are the same model.
func contributeModelKey(id string) string {
	id = id[strings.LastIndex(id, "/")+1:]
	return strings.NewReplacer(".", "-", ":", "-").Replace(strings.ToLower(strings.TrimSpace(id)))
}

// contributeModelLine returns the part of key before its version, such as
// "claude-sonnet-" for claude-sonnet-5-5. ok is false when the vendor is not
// checked or key has no version.
func contributeModelLine(key string) (line string, ok bool) {
	for _, vendor := range checkedContributeModelVendors {
		if strings.HasPrefix(key, vendor) {
			i := strings.IndexAny(key, "0123456789")
			if i < 0 {
				return "", false
			}
			return key[:i], true
		}
	}
	return "", false
}

// existingContributeModels drops the names that stand for no registered model
// and the second spelling of one that does (claude-sonnet-5.5 after
// claude-sonnet-5-5). seen carries the spellings already listed. A name from a
// model line with no registered id is kept: hive cannot tell whether it exists.
// dropped is true when a name was left out because it does not exist.
func existingContributeModels(names []string, seen map[string]bool) (out []string, dropped bool) {
	for _, name := range names {
		key := strings.TrimRight(contributeModelKey(name), "-*")
		if line, ok := contributeModelLine(key); ok && knownContributeModelLines[line] {
			if !isKnownContributeModel(key) {
				dropped = true
				continue
			}
			spelling := strings.ReplaceAll(strings.ToLower(name), ".", "-")
			if seen[spelling] {
				continue
			}
			seen[spelling] = true
		}
		out = append(out, name)
	}
	return out, dropped
}

// isKnownContributeModel reports whether key is a registered model, or the
// start of one: gemini-4-hydrogen stands for gemini-4-hydrogen-high.
func isKnownContributeModel(key string) bool {
	for _, known := range knownContributeModels {
		if known == key || strings.HasPrefix(known, key+"-") {
			return true
		}
	}
	return false
}
