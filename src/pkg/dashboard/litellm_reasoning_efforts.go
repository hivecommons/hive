package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// LiteLLM reasoning effort (hivecommons/hive#21416): a litellm agent's effort
// is sent as `reasoning_effort` on each gateway request, so which levels
// exist is a property of the selected model. The gateway's /model/info says
// which models take one: a model whose supported_openai_params include
// "reasoning_effort" (or that lists reasoning_effort_levels) gets its listed
// levels, or config.LiteLLMDefaultReasoningEfforts when the list is empty.

const (
	// liteLLMEffortTTL is how long a fetched effort table is reused.
	liteLLMEffortTTL = 5 * time.Minute
	// liteLLMEffortRetry is how long a failed or empty fetch waits before
	// it is retried, so a gateway that was briefly down does not hide the
	// effort picker for a whole TTL.
	liteLLMEffortRetry = 30 * time.Second
	// liteLLMReasoningEffortParam is the OpenAI parameter a gateway lists
	// in supported_openai_params when the model accepts an effort.
	liteLLMReasoningEffortParam = "reasoning_effort"
)

type liteLLMEffortEntry struct {
	levels      map[string][]string
	attemptedAt time.Time
	inFlight    bool
}

// liteLLMEffortCache holds effort tables keyed by the litellm endpoint list.
var liteLLMEffortCache = struct {
	sync.Mutex
	entries map[string]*liteLLMEffortEntry
}{entries: map[string]*liteLLMEffortEntry{}}

// liteLLMEffortNow is the cache clock; tests may swap it.
var liteLLMEffortNow = time.Now

// parseLiteLLMReasoningEfforts reads a LiteLLM /model/info body into
// model name → effort levels, for the models that advertise reasoning-effort
// support. Levels come from reasoning_effort_levels (on model_info or the
// entry itself); an empty list falls back to the default OpenAI levels.
func parseLiteLLMReasoningEfforts(r io.Reader) (map[string][]string, error) {
	var body struct {
		Data []struct {
			ModelName string   `json:"model_name"`
			Levels    []string `json:"reasoning_effort_levels"`
			ModelInfo struct {
				SupportedParams []string `json:"supported_openai_params"`
				Levels          []string `json:"reasoning_effort_levels"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(r, maxModelInfoBody)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode model info: %w", err)
	}
	out := map[string][]string{}
	for _, d := range body.Data {
		name := strings.TrimSpace(d.ModelName)
		if name == "" {
			continue
		}
		if _, seen := out[name]; seen {
			continue
		}
		levels := cleanEffortLevels(d.ModelInfo.Levels)
		if len(levels) == 0 {
			levels = cleanEffortLevels(d.Levels)
		}
		supported := len(levels) > 0
		for _, p := range d.ModelInfo.SupportedParams {
			if strings.EqualFold(strings.TrimSpace(p), liteLLMReasoningEffortParam) {
				supported = true
			}
		}
		if !supported {
			continue
		}
		if len(levels) == 0 {
			levels = append([]string(nil), config.LiteLLMDefaultReasoningEfforts...)
		}
		out[name] = levels
	}
	return out, nil
}

// cleanEffortLevels trims, lowercases and dedupes advertised levels.
func cleanEffortLevels(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// fetchLiteLLMReasoningEfforts reads every litellm endpoint's /model/info and
// merges the effort tables (first endpoint wins for a model). It fails only
// when no endpoint answered.
func (s *Server) fetchLiteLLMReasoningEfforts(endpoints []string) (map[string][]string, error) {
	key := s.inferenceAPIKey(config.GatewayKindLiteLLM)
	caBundle := ""
	if gw := s.resolveGatewayForBackend(config.GatewayKindLiteLLM); gw != nil {
		caBundle = gw.CABundle
	} else if s.deps != nil && s.deps.Config != nil {
		caBundle = s.deps.Config.Governor.LiteLLM.CABundle
	}
	client := costHTTPClient(caBundle)
	client.Timeout = inferenceModelQueryTimeout
	client.CheckRedirect = noRedirectToPrivate

	merged := map[string][]string{}
	var lastErr error
	answered := false
	for _, ep := range endpoints {
		table, err := fetchLiteLLMReasoningEffortsFrom(client, ep, key)
		if err != nil {
			lastErr = err
			continue
		}
		answered = true
		for m, levels := range table {
			if _, ok := merged[m]; !ok {
				merged[m] = levels
			}
		}
	}
	if !answered {
		if lastErr == nil {
			lastErr = errors.New("no litellm endpoint configured")
		}
		return nil, lastErr
	}
	return merged, nil
}

func fetchLiteLLMReasoningEffortsFrom(client *http.Client, endpoint, key string) (map[string][]string, error) {
	req, err := http.NewRequest(http.MethodGet, liteLLMModelInfoURL(endpoint), nil)
	if err != nil {
		return nil, fmt.Errorf("build model info request: %w", err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("model info request failed: %w", err)
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model info returned HTTP %d", resp.StatusCode)
	}
	return parseLiteLLMReasoningEfforts(resp.Body)
}

// liteLLMReasoningEfforts is the cached model → effort levels table for the
// litellm backend's registered endpoints; nil when none are registered or
// the gateway has not answered yet. A stale table is refreshed in place,
// bounded by inferenceModelQueryTimeout per endpoint; concurrent callers get
// the previous table meanwhile.
func (s *Server) liteLLMReasoningEfforts() map[string][]string {
	endpoints, ok := s.getInferenceEndpoints(config.GatewayKindLiteLLM)
	if !ok || len(endpoints) == 0 {
		return nil
	}
	cacheKey := strings.Join(endpoints, ",")

	liteLLMEffortCache.Lock()
	e := liteLLMEffortCache.entries[cacheKey]
	if e == nil {
		e = &liteLLMEffortEntry{}
		liteLLMEffortCache.entries[cacheKey] = e
	}
	ttl := liteLLMEffortTTL
	if len(e.levels) == 0 {
		ttl = liteLLMEffortRetry
	}
	stale := !e.inFlight && (e.attemptedAt.IsZero() || liteLLMEffortNow().Sub(e.attemptedAt) >= ttl)
	if stale {
		e.inFlight = true
		e.attemptedAt = liteLLMEffortNow()
	}
	levels := e.levels
	liteLLMEffortCache.Unlock()
	if !stale {
		return levels
	}

	table, err := s.fetchLiteLLMReasoningEfforts(endpoints)
	liteLLMEffortCache.Lock()
	defer liteLLMEffortCache.Unlock()
	e.inFlight = false
	if err != nil {
		if s.logger != nil {
			s.logger.Debug("litellm reasoning-effort discovery failed", "error", err)
		}
		return e.levels
	}
	e.levels = table
	return e.levels
}

// liteLLMReasoningEffortsForModel returns the effort levels the litellm
// gateway advertises for model (the backend default model when model is
// empty), or nil when the model takes no effort.
func (s *Server) liteLLMReasoningEffortsForModel(model string) []string {
	model = strings.TrimSpace(model)
	if model == "" {
		model = s.inferenceBackendDefaultModel(config.GatewayKindLiteLLM)
	}
	return matchOmpEffortLevels(s.liteLLMReasoningEfforts(), model)
}
