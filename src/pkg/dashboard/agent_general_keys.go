package dashboard

import (
	"sort"
	"strconv"
	"strings"
)

// agentGeneralKeys is every key PUT /api/config/agent/{name}/general reads.
// The handler decodes its body into a free-form map and picks keys out of
// it, so a key it does not read (a field name that differs between the page
// and the handler, a typo in an API call) used to be ignored and the save
// answered as done. With this list the handler refuses such a key by name
// (hivecommons/hive#27678).
//
// TestAgentGeneralKeysCoverTheHandler reads the handler's source and fails
// when it reads a key that is missing here, so a new field cannot be added
// to the handler and refused by its own allow-list.
var agentGeneralKeys = func() map[string]bool {
	keys := []string{
		"aliases", "autoCompactWindowTokens", "beadRole", "bobSessionLabel", "cavemanMode",
		"clearOnKick", "cliPinned", "cliPinValue", "color", "continuous", "continuousBudgetPct",
		"continuousCooldown", "contributorFirst", "contributorFirstGrace", "definitionSource",
		"description", "detectKeywords", "displayName", "emoji", "enabled", "engine", "explainMode",
		"headlessTurns", "includeRepos", "jevMode", "kickTemplate", "laneKeywords", "launchCmd",
		"maxContextTokens", "mode", "model", "onDemand", "promptSource", "replicas", "repos",
		"restartStrategy", "role", "sandboxEnabled", "sandboxSubstrate", "sortOrder", "staleTimeout",
		agentGitHubCapField,
	}
	keys = append(keys, sandboxEditKeys...)
	keys = append(keys, sandboxCopyFromKeys...)
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out
}()

// unknownAgentGeneralKeys returns, sorted, the keys of body the General
// handler does not read.
func unknownAgentGeneralKeys(body map[string]interface{}) []string {
	var unknown []string
	for k := range body {
		if !agentGeneralKeys[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// bodyNumber reads a number from a free-form body value: a JSON number, or
// the text of one, which is what a number box sends when the page reads it
// as text.
func bodyNumber(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}
