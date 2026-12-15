package agent

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux"
)

// agyOrchestratorSettingsMaxBytes bounds the settings read: the file is a
// small JSON document, and attribution must never stall on a huge one.
const agyOrchestratorSettingsMaxBytes = 1 << 20

// agyOrchestratorSettingsMaxDepth bounds how deep the settings walk goes.
const agyOrchestratorSettingsMaxDepth = 4

// AgyOrchestratorPair is crux.AgyOrchestratorPair.
type AgyOrchestratorPair = crux.AgyOrchestratorPair

// AgyOrchestratorPair reads the planner and executor saved in the named
// agent's agy settings, under the same HOME the launch exports. ok=false when
// the agent is unknown to the manager. It only reads files and never touches
// the launch. The manager lock is released before the read.
func (m *Manager) AgyOrchestratorPair(agentName string) (AgyOrchestratorPair, bool) {
	m.mu.RLock()
	agent, exists := m.agents[agentName]
	var home string
	if exists && agent != nil {
		home = AgentHome(agent.Name, agent.UID, effectiveBackend(agent))
	}
	m.mu.RUnlock()
	if !exists || agent == nil {
		return AgyOrchestratorPair{}, false
	}
	return ReadAgyOrchestratorPair(home), true
}

// ReadAgyOrchestratorPair reads the planner and executor from
// <home>/.gemini/antigravity-cli/settings.json. agy does not document the
// file's layout, so the read is tolerant: it looks for keys naming the
// planner and executor ("planner", "plannerModel", "orchestrator.executor",
// ...), either holding the model id directly or an object with a model and
// an effort, and for sibling "<role>Effort" keys. Anything missing,
// unreadable or not a plain model id stays "", so the caller records unknown
// rather than a guess.
func ReadAgyOrchestratorPair(home string) AgyOrchestratorPair {
	if strings.TrimSpace(home) == "" {
		return AgyOrchestratorPair{}
	}
	f, err := os.Open(filepath.Join(home, geminiHomeDirName, "antigravity-cli", "settings.json"))
	if err != nil {
		return AgyOrchestratorPair{}
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, agyOrchestratorSettingsMaxBytes))
	if err != nil {
		return AgyOrchestratorPair{}
	}
	var root map[string]any
	if json.Unmarshal(raw, &root) != nil {
		return AgyOrchestratorPair{}
	}
	var pair AgyOrchestratorPair
	pair.PlannerModel, pair.PlannerEffort = findAgyOrchestratorRole(root, "planner", 0)
	pair.ExecutorModel, pair.ExecutorEffort = findAgyOrchestratorRole(root, "executor", 0)
	return pair
}

// findAgyOrchestratorRole returns the first model and effort found for role
// in obj, walking nested objects in sorted key order so the result is
// deterministic.
func findAgyOrchestratorRole(obj map[string]any, role string, depth int) (model, effort string) {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		nk := agyNormalizeSettingsKey(k)
		if !strings.Contains(nk, role) {
			continue
		}
		switch v := obj[k].(type) {
		case string:
			if strings.Contains(nk, "effort") {
				if effort == "" {
					effort = agySettingsValue(v)
				}
			} else if model == "" {
				model = agySettingsValue(v)
			}
		case map[string]any:
			m, e := agyRoleObject(v)
			if model == "" {
				model = m
			}
			if effort == "" {
				effort = e
			}
		}
	}
	if model != "" || depth >= agyOrchestratorSettingsMaxDepth {
		return model, effort
	}
	for _, k := range keys {
		if strings.Contains(agyNormalizeSettingsKey(k), role) {
			continue
		}
		if child, ok := obj[k].(map[string]any); ok {
			if m, e := findAgyOrchestratorRole(child, role, depth+1); m != "" {
				if effort == "" {
					effort = e
				}
				return m, effort
			}
		}
	}
	return model, effort
}

// agyRoleObject reads a role object such as {"model": "...", "effort": "..."}.
func agyRoleObject(obj map[string]any) (model, effort string) {
	byKey := make(map[string]string, len(obj))
	for k, v := range obj {
		if s, ok := v.(string); ok {
			byKey[agyNormalizeSettingsKey(k)] = s
		}
	}
	for _, k := range []string{"model", "modelid", "id", "name"} {
		if model = agySettingsValue(byKey[k]); model != "" {
			break
		}
	}
	for _, k := range []string{"effort", "reasoningeffort", "thinkingeffort"} {
		if effort = agySettingsValue(byKey[k]); effort != "" {
			break
		}
	}
	return model, effort
}

func agyNormalizeSettingsKey(k string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '_', '-', ' ', '.':
			return -1
		}
		return r
	}, strings.ToLower(k))
}

// agySettingsValue turns a saved value into a single trailer token: a
// display name such as "Claude Opus 5.5" becomes "claude-opus-5.5". A value
// with characters outside a plain model id, or an implausibly long one, is
// dropped so the attribution trailer can never be broken or abused by it.
func agySettingsValue(v string) string {
	v = strings.ToLower(strings.Join(strings.Fields(v), "-"))
	if v == "" || len(v) > 128 {
		return ""
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '-', r == '.', r == '_', r == '/', r == ':', r == '@':
		default:
			return ""
		}
	}
	return v
}
