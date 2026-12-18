package dashboard

import (
	"math"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// Pairwise eval outcomes and Bradley-Terry ratings per model x effort x
// configuration (hivecommons/hive#22351 and #22358, family #22316).
//
// Ratings are computed from the pairwise outcomes eval_scoring.go produces,
// never from production run data, and are exposed with a `source: "eval"`
// marker so no consumer can mistake them for the production effective-models
// score. They never feed the production effectiveness score - that
// separation is the family's acceptance criterion.
//
// Method (a hive decision recorded on #22358): Bradley-Terry rather than Elo
// because it is order-independent - the rating does not depend on the order
// pairs arrived in. Ties count as half a win each. Strengths are fitted by
// iterative minorization-maximization (MM) and normalized to a mean of 100,
// so a rating of 100 is an average configuration and 150 is materially
// stronger. 95% intervals come from 200 bootstrap resamples over EVAL
// ENTRIES (resampling entries, not pairs, keeps within-entry dependence
// intact), with a FIXED SEED so the served numbers are reproducible.

// evalRatingMinPairs is the minimum compared pairs a configuration needs
// before it is rated (#22358). Fewer pairs: the row is listed with its
// counts but the rating and interval are withheld - a strength fitted on
// two comparisons is noise dressed as a number.
const evalRatingMinPairs = 5

// evalBootstrapResamples is the bootstrap sample count; evalBootstrapSeed is
// the fixed seed that makes the intervals reproducible run-to-run.
const (
	evalBootstrapResamples = 200
	evalBootstrapSeed      = 22316
)

// evalMMMaxIterations and evalMMTolerance bound the MM fit.
const (
	evalMMMaxIterations = 200
	evalMMTolerance     = 1e-9
)

// evalHeadToHeadRow is one configuration's head-to-head line.
type evalHeadToHeadRow struct {
	Config      string `json:"config"` // the raw model\x00effort\x00runconfig key
	Model       string `json:"model"`
	Effort      string `json:"effort,omitempty"`
	RunConfigID string `json:"run_config_id,omitempty"`
	Label       string `json:"label"`
	// Rating is the Bradley-Terry strength on the mean-100 scale. Omitted
	// (nil) for configurations below evalRatingMinPairs: listed but unrated.
	Rating *float64 `json:"rating,omitempty"`
	// IntervalLo / IntervalHi are the bootstrap 95% bounds on the same
	// scale. Omitted with the rating.
	IntervalLo *float64 `json:"interval_lo,omitempty"`
	IntervalHi *float64 `json:"interval_hi,omitempty"`
	Wins       int      `json:"wins"`
	Ties       int      `json:"ties"`
	Losses     int      `json:"losses"`
	// Evals is how many eval runs this configuration produced; Pairs is how
	// many comparisons it took part in (the sample size behind the rating).
	Evals int `json:"evals"`
	Pairs int `json:"pairs"`
	// JudgeWins / JudgeTies / JudgeLosses are the SEPARATE blinded-judge
	// column (#22359): never merged into the automated counts above.
	JudgeWins   int `json:"judge_wins,omitempty"`
	JudgeTies   int `json:"judge_ties,omitempty"`
	JudgeLosses int `json:"judge_losses,omitempty"`
}

// evalHeadToHeadResponse is what both rating endpoints serve.
type evalHeadToHeadResponse struct {
	WindowDays int                 `json:"window_days"`
	Source     string              `json:"source"` // always "eval"
	Rows       []evalHeadToHeadRow `json:"rows"`
	// JudgeEnabled reports whether the LLM-judge comparison is configured;
	// the judge columns are zero (not absent) when it is not.
	JudgeEnabled bool `json:"judge_enabled"`
}

// bradleyTerryMM fits Bradley-Terry strengths to pairwise outcomes by
// iterative MM. Ties count as half a win each. The returned strengths are
// normalized to a mean of 1.0. Deterministic: iteration starts from uniform
// strengths and keys are processed in sorted order. A configuration with no
// comparisons keeps strength 1 (it is filtered out by the min-pairs rule
// before display anyway).
func bradleyTerryMM(pairs []evalPairOutcome) map[string]float64 {
	keys := map[string]bool{}
	wins := map[string]float64{}
	matchups := map[string]map[string]float64{}
	for _, p := range pairs {
		keys[p.A] = true
		keys[p.B] = true
		if matchups[p.A] == nil {
			matchups[p.A] = map[string]float64{}
		}
		if matchups[p.B] == nil {
			matchups[p.B] = map[string]float64{}
		}
		matchups[p.A][p.B]++
		matchups[p.B][p.A]++
		switch p.Outcome {
		case "a":
			wins[p.A]++
		case "b":
			wins[p.B]++
		default: // tie: half a win each
			wins[p.A] += 0.5
			wins[p.B] += 0.5
		}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	strength := make(map[string]float64, len(sorted))
	for _, k := range sorted {
		strength[k] = 1.0
	}
	for iter := 0; iter < evalMMMaxIterations; iter++ {
		maxDelta := 0.0
		next := make(map[string]float64, len(sorted))
		for _, k := range sorted {
			denom := 0.0
			for opp, n := range matchups[k] {
				denom += n / (strength[k] + strength[opp])
			}
			if denom <= 0 || wins[k] <= 0 {
				next[k] = strength[k]
				continue
			}
			// MM update: strength = wins / denom. Floor at a small epsilon
			// so an all-losing configuration converges instead of hitting
			// zero and dividing by zero next round.
			v := wins[k] / denom
			if v < 1e-6 {
				v = 1e-6
			}
			next[k] = v
			if d := math.Abs(v - strength[k]); d > maxDelta {
				maxDelta = d
			}
		}
		strength = next
		if maxDelta < evalMMTolerance {
			break
		}
	}
	// Normalize to mean 1.
	sum := 0.0
	for _, k := range sorted {
		sum += strength[k]
	}
	if sum > 0 && len(sorted) > 0 {
		scale := float64(len(sorted)) / sum
		for _, k := range sorted {
			strength[k] *= scale
		}
	}
	return strength
}

// bootstrapEvalEntryPairs resamples EVAL ENTRIES with replacement and returns
// the concatenated pair list of the resample (cluster bootstrap). entries is
// the pair list grouped by eval id, in a fixed order.
func bootstrapEvalEntryPairs(entries [][]evalPairOutcome, rng *rand.Rand) []evalPairOutcome {
	if len(entries) == 0 {
		return nil
	}
	var out []evalPairOutcome
	for i := 0; i < len(entries); i++ {
		out = append(out, entries[rng.Intn(len(entries))]...)
	}
	return out
}

// groupPairsByEntry groups pairs by eval id, with a deterministic entry
// order.
func groupPairsByEntry(pairs []evalPairOutcome) [][]evalPairOutcome {
	byEntry := map[string][]evalPairOutcome{}
	for _, p := range pairs {
		byEntry[p.EvalID] = append(byEntry[p.EvalID], p)
	}
	ids := make([]string, 0, len(byEntry))
	for id := range byEntry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([][]evalPairOutcome, 0, len(ids))
	for _, id := range ids {
		out = append(out, byEntry[id])
	}
	return out
}

// computeEvalHeadToHead builds the head-to-head rows from scored results:
// pairwise outcomes, Bradley-Terry fit, bootstrap intervals, per-configuration
// counts and the separate judge column.
func computeEvalHeadToHead(recs []EvalRunRecord, pairs []evalPairOutcome, judgePairs []evalJudgePairRecord) evalHeadToHeadResponse {
	rows := map[string]*evalHeadToHeadRow{}
	for _, rec := range recs {
		key := evalConfigKey(rec)
		row := rows[key]
		if row == nil {
			row = &evalHeadToHeadRow{
				Config:      key,
				Model:       rec.Model,
				Effort:      rec.Effort,
				RunConfigID: "",
				Label:       evalConfigLabel(rec),
			}
			if rec.RunConfig != nil {
				row.RunConfigID = rec.RunConfig.current().ID
			}
			rows[key] = row
		}
		row.Evals++
	}
	for _, p := range pairs {
		a, b := rows[p.A], rows[p.B]
		if a == nil || b == nil {
			continue
		}
		a.Pairs++
		b.Pairs++
		switch p.Outcome {
		case "a":
			a.Wins++
			b.Losses++
		case "b":
			b.Wins++
			a.Losses++
		default:
			a.Ties++
			b.Ties++
		}
	}
	// The separate judge column (#22359): judge preferences never touch the
	// automated counts or the rating.
	for _, jp := range judgePairs {
		a, b := rows[jp.A], rows[jp.B]
		if a == nil || b == nil {
			continue
		}
		switch jp.Preference {
		case "a":
			a.JudgeWins++
			b.JudgeLosses++
		case "b":
			b.JudgeWins++
			a.JudgeLosses++
		default:
			a.JudgeTies++
			b.JudgeTies++
		}
	}
	strength := bradleyTerryMM(pairs)
	// Bootstrap intervals over eval entries, fixed seed.
	entries := groupPairsByEntry(pairs)
	rng := rand.New(rand.NewSource(evalBootstrapSeed)) // #nosec G404 -- fixed-seed bootstrap resampling so served intervals are reproducible; not a security decision
	lo := map[string]float64{}
	hi := map[string]float64{}
	samples := map[string][]float64{}
	for i := 0; i < evalBootstrapResamples; i++ {
		bs := bradleyTerryMM(bootstrapEvalEntryPairs(entries, rng))
		for k, v := range bs {
			if _, ok := rows[k]; ok {
				samples[k] = append(samples[k], v)
			}
		}
	}
	for k, s := range samples {
		sort.Float64s(s)
		lo[k] = s[(len(s)*25)/1000]
		hi[k] = s[(len(s)*975)/1000]
	}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := evalHeadToHeadResponse{Rows: make([]evalHeadToHeadRow, 0, len(keys)), Source: "eval"}
	for _, k := range keys {
		row := rows[k]
		if row.Pairs >= evalRatingMinPairs {
			rating := 100 * strength[k]
			row.Rating = &rating
			if l, ok := lo[k]; ok && l > 0 {
				loV := 100 * l
				hiV := 100 * hi[k]
				row.IntervalLo = &loV
				row.IntervalHi = &hiV
			}
		}
		out.Rows = append(out.Rows, *row)
	}
	// Strongest first among rated; unrated after, alphabetical.
	sort.SliceStable(out.Rows, func(i, j int) bool {
		ri, rj := out.Rows[i], out.Rows[j]
		switch {
		case ri.Rating != nil && rj.Rating != nil:
			if *ri.Rating != *rj.Rating {
				return *ri.Rating > *rj.Rating
			}
		case ri.Rating != nil:
			return true
		case rj.Rating != nil:
			return false
		}
		return ri.Label < rj.Label
	})
	return out
}

// evalHeadToHeadForWindow assembles the full head-to-head for a window.
func (s *Server) evalHeadToHeadForWindow(r *http.Request) (evalHeadToHeadResponse, error) {
	hub := s.contributeHub
	days := 30
	if v := r.URL.Query().Get("window"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 365 {
			days = n
		}
	} else if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 365 {
			days = n
		}
	}
	recs, err := readEvalRuns(hub.evalRunLogPath(), time.Duration(days)*24*time.Hour)
	if err != nil {
		return evalHeadToHeadResponse{}, err
	}
	// No merged-fix provider: v6's eval queue (#22369) carries no enqueue-time
	// fix snapshot, so scoring is tests-only until the queue grows one.
	scored := scoreEvalResults(recs, nil)
	pairs := buildEvalPairs(scored)
	judgePairs := readEvalJudgePairs(hub.evalJudgeLogPath())
	resp := computeEvalHeadToHead(recs, pairs, judgePairs)
	resp.WindowDays = days
	resp.JudgeEnabled = s.evalJudgeEnabled()
	return resp, nil
}

// handleContributeEvalRatings serves GET /api/contribute/eval/ratings
// (hivecommons/hive#22351): rows keyed by model x effort x configuration with
// rating, interval, wins, ties, losses and eval count, plus the source:"eval"
// marker.
func (s *Server) handleContributeEvalRatings(w http.ResponseWriter, r *http.Request) {
	resp, err := s.evalHeadToHeadForWindow(r)
	if err != nil {
		http.Error(w, "eval log unreadable", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, resp)
}

// handleContributeEvalHeadToHead serves GET /api/contribute/eval-head-to-head
// ?window= (hivecommons/hive#22358): the same rows the ratings endpoint
// serves - both pages must show identical numbers, so there is one
// aggregation path, not two that can drift.
func (s *Server) handleContributeEvalHeadToHead(w http.ResponseWriter, r *http.Request) {
	resp, err := s.evalHeadToHeadForWindow(r)
	if err != nil {
		http.Error(w, "eval log unreadable", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, resp)
}
