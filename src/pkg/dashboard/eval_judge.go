package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Optional blinded pairwise LLM-judge comparison of eval diffs
// (hivecommons/hive#22359, family #22316).
//
// OFF BY DEFAULT. The judge is enabled only when the operator sets a model
// (hub.eval_judge_model / HIVE_EVAL_JUDGE_MODEL) AND a positive daily cap
// (hub.eval_judge_max_per_day / HIVE_EVAL_JUDGE_MAX_PER_DAY) AND an
// OpenAI-compatible endpoint (HIVE_EVAL_JUDGE_ENDPOINT). It runs on the
// HUB's own configured model, never a contributor's account, so no
// contributor spend is involved.
//
// Judge results are a SEPARATE column in the head-to-head table, labelled
// "judge score", and are never merged into the automated win/tie/loss counts
// or the Bradley-Terry rating.

// evalJudgeLogFileName is the judge's append-only pair log, beside the eval
// result log. Separate from eval-runs.jsonl so judge outcomes can be
// recomputed or discarded without touching the raw results.
const evalJudgeLogFileName = "eval-judge.jsonl"

// evalJudgeLogPath is the default path; a var so tests point it elsewhere.
var evalJudgeLogPath = filepath.Join(defaultContributorsDir, evalJudgeLogFileName)

// evalJudgeHTTPTimeout bounds one judge model call.
const evalJudgeHTTPTimeout = 60 * time.Second

// evalJudgeMaxDiffChars bounds each diff inside the judge prompt: the model
// compares structure and approach, and an unbounded prompt is a cost and a
// prompt-injection surface (the diff is untrusted repo content).
const evalJudgeMaxDiffChars = 24_000

var evalJudgeMu sync.Mutex

// evalJudgePairRecord is one judged pair, as stored in eval-judge.jsonl.
// A and B are the configuration keys in the SHUFFLED order the judge saw;
// the stored preference refers to those labels.
type evalJudgePairRecord struct {
	TS         string `json:"ts"`
	EvalID     string `json:"eval_id"`
	A          string `json:"a"`
	B          string `json:"b"`
	Preference string `json:"preference"` // "a" | "b" | "tie"
	JudgeModel string `json:"judge_model"`
	// Error records a failed judge call for the pair (kept so the operator
	// sees the gap instead of a silently missing comparison). Preference is
	// empty on an error row.
	Error string `json:"error,omitempty"`
}

// evalJudgeLogPathFor resolves the judge log path for a hub.
func (h *ContributeWSHub) evalJudgeLogPath() string {
	if h != nil && h.evalJudgeLogFile != "" {
		return h.evalJudgeLogFile
	}
	return evalJudgeLogPath
}

// readEvalJudgePairs reads the live judge log, oldest first.
func readEvalJudgePairs(path string) []evalJudgePairRecord {
	evalJudgeMu.Lock()
	data, err := os.ReadFile(path)
	evalJudgeMu.Unlock()
	if err != nil {
		return nil
	}
	out := []evalJudgePairRecord{}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec evalJudgePairRecord
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Preference != "" {
			out = append(out, rec)
		}
	}
	return out
}

// appendEvalJudgePair appends one judge pair record. Best-effort telemetry.
func (h *ContributeWSHub) appendEvalJudgePair(rec evalJudgePairRecord) {
	rec.TS = time.Now().UTC().Format(time.RFC3339)
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	evalJudgeMu.Lock()
	defer evalJudgeMu.Unlock()
	path := h.evalJudgeLogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

// evalJudgeEndpoint returns the configured OpenAI-compatible endpoint base
// URL, empty when unset.
func evalJudgeEndpoint() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("HIVE_EVAL_JUDGE_ENDPOINT")), "/")
}

// evalJudgeAPIKey returns the optional bearer key for the judge endpoint.
func evalJudgeAPIKey() string {
	return strings.TrimSpace(os.Getenv("HIVE_EVAL_JUDGE_API_KEY"))
}

// evalJudgeConfig is the resolved judge posture: model, cap, endpoint.
type evalJudgeConfig struct {
	Model     string
	MaxPerDay int
	Endpoint  string
}

// evalJudgeEnabled reports whether the judge is configured on: model set,
// positive daily cap, and an endpoint to call. Anything less keeps the judge
// fully off - no judge call is ever made (the disabled-by-default
// acceptance criterion).
func (s *Server) evalJudgeEnabled() bool {
	cfg := s.evalJudgeConfig()
	return cfg.Model != "" && cfg.MaxPerDay > 0 && cfg.Endpoint != ""
}

// evalJudgeConfig resolves the judge configuration from the hub config and
// its env overrides.
func (s *Server) evalJudgeConfig() evalJudgeConfig {
	cfg := evalJudgeConfig{Endpoint: evalJudgeEndpoint()}
	if s != nil && s.deps != nil && s.deps.Config != nil {
		cfg.Model = s.deps.Config.HubView().EffectiveEvalJudgeModel()
		cfg.MaxPerDay = s.deps.Config.HubView().EffectiveEvalJudgeMaxPerDay()
	}
	if cfg.Model == "" {
		cfg.Model = strings.TrimSpace(os.Getenv("HIVE_EVAL_JUDGE_MODEL"))
	}
	if cfg.MaxPerDay == 0 {
		if v := strings.TrimSpace(os.Getenv("HIVE_EVAL_JUDGE_MAX_PER_DAY")); v != "" {
			if n, err := parseInt(v); err == nil && n > 0 {
				cfg.MaxPerDay = n
			}
		}
	}
	return cfg
}

func parseInt(s string) (int, error) {
	var n int
	_, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	return n, err
}

// evalJudgeShuffle is the order-randomization seam: true means the FIRST
// result's diff is presented as "A". Seeded from the clock in production;
// tests pin it.
var evalJudgeShuffle = func() bool {
	return rand.New(rand.NewSource(time.Now().UnixNano())).Intn(2) == 0 // #nosec G404 -- clock-seeded coin flip that only picks judge presentation order; not a security decision
}

// buildEvalJudgePrompt renders the blinded judge prompt for one pair: the
// issue text and the two diffs, labelled A and B in the given (already
// shuffled) order. BLINDED BY CONSTRUCTION: the builder receives only the
// issue and the diffs - no model name, no contributor, no configuration -
// and adds none, so no identifying string can leak into the prompt. Diffs
// are bounded; the truncation marker is part of what the judge sees.
func buildEvalJudgePrompt(issueTitle, issueBody, diffA, diffB string) string {
	var b strings.Builder
	b.WriteString("You are judging two candidate fixes for the same issue. ")
	b.WriteString("The two diffs are labelled A and B. Judge ONLY the quality of the fix: correctness, completeness, and fit with the issue.\n\n")
	b.WriteString("Issue:\n")
	b.WriteString(truncateJudgeText(issueTitle+"\n\n"+issueBody, 4000))
	b.WriteString("\n\n--- Diff A ---\n")
	b.WriteString(boundJudgeDiff(diffA))
	b.WriteString("\n\n--- Diff B ---\n")
	b.WriteString(boundJudgeDiff(diffB))
	b.WriteString("\n\nAnswer with exactly one line: 'A', 'B', or 'TIE'.")
	return b.String()
}

// boundJudgeDiff bounds one diff inside the judge prompt.
func boundJudgeDiff(diff string) string {
	r := []rune(diff)
	if len(r) <= evalJudgeMaxDiffChars {
		return diff
	}
	return string(r[:evalJudgeMaxDiffChars]) + "\n… (diff truncated)"
}

// truncateJudgeText bounds a free-text prompt segment.
func truncateJudgeText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "… (truncated)"
}

// evalJudgeHTTPPost is the judge's HTTP seam: posts a chat completion and
// returns the reply text. Tests replace it; production uses the
// OpenAI-compatible endpoint.
var evalJudgeHTTPPost = func(ctx context.Context, endpoint, model, apiKey, prompt string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model":       model,
		"temperature": 0,
		"max_tokens":  8,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{Timeout: evalJudgeHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("judge endpoint returned %d", resp.StatusCode)
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil {
		return "", err
	}
	if len(reply.Choices) == 0 {
		return "", fmt.Errorf("judge endpoint returned no choices")
	}
	return reply.Choices[0].Message.Content, nil
}

// normalizeEvalJudgePreference maps the model's reply onto the closed
// vocabulary. Anything unrecognizable is a tie - a judge that cannot say
// must not decide.
func normalizeEvalJudgePreference(reply string) string {
	switch strings.ToUpper(strings.TrimSpace(strings.Trim(strings.TrimSpace(reply), "`\"'."))) {
	case "A":
		return "a"
	case "B":
		return "b"
	default:
		return "tie"
	}
}

// runEvalJudgePass judges up to the remaining daily cap of UNJUDGED pairs
// (#22359). Pairs already judged (by eval id + ordered config pair) are
// skipped, so repeated invocations are incremental. Returns how many pairs
// were judged and how many calls failed.
func (s *Server) runEvalJudgePass(ctx context.Context, now time.Time) (judged, failed int) {
	hub := s.contributeHub
	if hub == nil || !s.evalJudgeEnabled() {
		return 0, 0
	}
	cfg := s.evalJudgeConfig()
	recs, err := readEvalRuns(hub.evalRunLogPath(), 0)
	if err != nil {
		return 0, 0
	}
	// No merged-fix provider: v6's eval queue (#22369) carries no enqueue-time
	// fix snapshot, so the pairs the judge sees are tests-only.
	scored := scoreEvalResults(recs, nil)
	pairs := buildEvalPairs(scored)
	// Already-judged pairs, keyed on eval id + sorted config pair.
	done := map[string]bool{}
	for _, jp := range readEvalJudgePairs(hub.evalJudgeLogPath()) {
		done[jp.EvalID+"\x00"+minMaxKey(jp.A, jp.B)] = true
	}
	// Today's judge calls, for the daily cap.
	today := evalDayKey(now)
	todayCount := 0
	evalJudgeMu.Lock()
	data, _ := os.ReadFile(hub.evalJudgeLogPath())
	evalJudgeMu.Unlock()
	for _, line := range strings.Split(string(data), "\n") {
		var rec evalJudgePairRecord
		if json.Unmarshal([]byte(line), &rec) == nil && strings.HasPrefix(rec.TS, today) {
			todayCount++
		}
	}
	budget := cfg.MaxPerDay - todayCount
	if budget <= 0 {
		return 0, 0
	}
	// The issue text for the prompt comes from the eval queue entry.
	entryTitleBody := evalEntryTitleBodyProvider(hub)
	for _, p := range pairs {
		if judged+failed >= budget {
			break
		}
		key := p.EvalID + "\x00" + minMaxKey(p.A, p.B)
		if done[key] {
			continue
		}
		var resA, resB *evalScoredResult
		for i := range scored {
			if scored[i].EvalID == p.EvalID {
				switch evalConfigKey(scored[i].EvalRunRecord) {
				case p.A:
					resA = &scored[i]
				case p.B:
					resB = &scored[i]
				}
			}
		}
		if resA == nil || resB == nil {
			continue
		}
		title, body := entryTitleBody(p.EvalID)
		// Shuffle which diff is "A" for the judge, then map the preference
		// back onto the pair's own A/B so the stored record is stable.
		firstIsA := evalJudgeShuffle()
		var diffA, diffB string
		if firstIsA {
			diffA, diffB = resA.Diff, resB.Diff
		} else {
			diffA, diffB = resB.Diff, resA.Diff
		}
		prompt := buildEvalJudgePrompt(title, body, diffA, diffB)
		rec := evalJudgePairRecord{EvalID: p.EvalID, A: p.A, B: p.B, JudgeModel: cfg.Model}
		reply, err := evalJudgeHTTPPost(ctx, cfg.Endpoint, cfg.Model, evalJudgeAPIKey(), prompt)
		if err != nil {
			rec.Error = truncateFailureReason(err.Error())
			failed++
		} else {
			pref := normalizeEvalJudgePreference(reply)
			if !firstIsA {
				// The judge's "A" was the pair's B: swap back.
				switch pref {
				case "a":
					pref = "b"
				case "b":
					pref = "a"
				}
			}
			rec.Preference = pref
			judged++
		}
		hub.appendEvalJudgePair(rec)
	}
	return judged, failed
}

// minMaxKey renders two config keys in sorted order, the judged-pair
// identity.
func minMaxKey(a, b string) string {
	if a <= b {
		return a + "\x00" + b
	}
	return b + "\x00" + a
}

// evalEntryTitleBodyProvider names the issue a judged pair ran on. v6's
// eval queue (#22369) carries no enqueue-time issue snapshot, so the title
// is the entry's owner/repo#number and the body is empty; the prompt still
// tells the judge what the two diffs were asked to do.
func evalEntryTitleBodyProvider(hub *ContributeWSHub) func(string) (string, string) {
	byID := map[string]EvalQueueEntry{}
	if hub != nil {
		for _, e := range hub.evalQueueStore().List() {
			byID[e.EvalID] = e
		}
	}
	return func(id string) (string, string) {
		e := byID[id]
		if e.Repo == "" {
			return "", ""
		}
		return fmt.Sprintf("%s#%d", e.Repo, e.Number), ""
	}
}

// handleContributeEvalJudgeRun serves POST /api/contribute/eval-judge
// (owner only): run one incremental judge pass within the remaining daily
// cap. Never on a GET - the judge spends hub-side tokens, so it must be an
// explicit operator action, never a page load.
func (s *Server) handleContributeEvalJudgeRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !adminMCPOwnerVerified(r) {
		http.Error(w, "owner only", http.StatusForbidden)
		return
	}
	if !s.evalJudgeEnabled() {
		http.Error(w, "eval judge is disabled (hub.eval_judge_model, hub.eval_judge_max_per_day, HIVE_EVAL_JUDGE_ENDPOINT)", http.StatusPreconditionFailed)
		return
	}
	judged, failed := s.runEvalJudgePass(r.Context(), time.Now())
	jsonResponse(w, map[string]any{
		"judged": judged,
		"failed": failed,
		"source": "eval",
		"kind":   "judge_score",
	})
}

