package improve

import (
	"sort"
	"strings"
	"time"
)

// Failure kinds a cluster counts.
const (
	KindRepeated          = "repeated"
	KindCorrected         = "corrected"
	KindGap               = "gap"
	KindUnsourced         = "unsourced"
	KindSlow              = "slow"
	KindResearchTruncated = "research_truncated"
	KindHedge             = "hedge"
	KindDirectAmbiguous   = "direct_ambiguous"
	KindChannelMismatch   = "channel_mismatch"
)

// Fix classes a candidate recommends.
const (
	FixAddKnowledge     = "add-knowledge"
	FixAddDirectSource  = "add-direct-source"
	FixPromptAck        = "prompt-ack-tuning"
	FixLatency          = "latency-work"
	FixResearchPipeline = "research-pipeline"
)

// Recommendation text, so a fix agent can act without re-triage.
var fixText = map[string]string{
	FixAddKnowledge:     "Add knowledge: the question cluster is repeated, a gap or unsourced. Add or correct a knowledge fact, doc page or retriever entry for this topic.",
	FixAddDirectSource:  "Add a direct source: the question cluster names a live fact (weather, an entity definition or a latest release) that a keyless direct source answers better than the general model. Qualified places or entities must resolve to the one the speaker named.",
	FixPromptAck:        "Prompt/answer tuning: the model answered, but the same question came back quickly or the answer was needlessly hedged. Tighten the answer prompt or ack timing for this class of question.",
	FixLatency:          "Latency work: this cluster is dominated by answers over the budget. Look at retrieval, model and speech path timing, not at knowledge.",
	FixResearchPipeline: "Research pipeline: deep-dive follow-ups came back truncated or unusable. Fix the research agent's summary path or the follow-up deadline, not Betty's knowledge.",
}

// Candidate is one ranked improvement candidate.
type Candidate struct {
	Theme    string `json:"theme"`
	Question string `json:"question"`
	Intent   string `json:"intent"`
	// Mode is chat or voice: the cluster never mixes the two.
	Mode           string         `json:"mode,omitempty"`
	Total          int            `json:"total"`
	Counts         map[string]int `json:"counts"`
	Score          float64        `json:"score"`
	FirstSeen      time.Time      `json:"first_seen"`
	LastSeen       time.Time      `json:"last_seen"`
	Samples        []string       `json:"samples"`
	Recommendation string         `json:"recommendation"`
}

// Weight of each failure kind in the ranking score.
var kindWeight = map[string]float64{
	KindRepeated:          3,
	KindCorrected:         2,
	KindGap:               2,
	KindUnsourced:         1,
	KindSlow:              1,
	KindResearchTruncated: 2,
	KindHedge:             1,
	KindDirectAmbiguous:   2,
	KindChannelMismatch:   1,
}

// clusterStat accumulates one theme.
type clusterStat struct {
	theme       string
	mode        string
	questions   map[string]int
	intents     map[string]int
	counts      map[string]int
	sources     map[string]int
	first, last time.Time
}

// Cluster groups the window's signals into ranked candidates. Transport
// failures and fallback answers are excluded: they are not knowledge
// problems. Signals with no question (chat or action turns) are not
// clustered. A candidate needs at least minEvidence negative signals.
func Cluster(signals []Signal, minEvidence int, slowMS int64) []Candidate {
	if minEvidence <= 0 {
		minEvidence = 1
	}
	stats := map[string]*clusterStat{}
	for _, sig := range signals {
		if sig.Outcome == OutcomeTransportFailure || sig.Source == SourceFallback {
			continue
		}
		theme := signalTheme(sig)
		if theme == "" {
			continue
		}
		st := stats[theme]
		if st == nil {
			st = &clusterStat{theme: theme, mode: sig.Mode, questions: map[string]int{}, intents: map[string]int{},
				counts: map[string]int{}, sources: map[string]int{}, first: sig.At, last: sig.At}
			stats[theme] = st
		}
		if sig.At.Before(st.first) {
			st.first = sig.At
		}
		if sig.At.After(st.last) {
			st.last = sig.At
		}
		q := NormalizeQuestion(sig.Question)
		if q != "" {
			st.questions[q]++
		}
		if sig.Intent != "" {
			st.intents[sig.Intent]++
		}
		if sig.Source != "" {
			st.sources[sig.Source]++
		}
		if sig.Repeated {
			st.counts[KindRepeated]++
		}
		if sig.Corrected {
			st.counts[KindCorrected]++
		}
		if sig.Outcome == OutcomeGap {
			st.counts[KindGap]++
		}
		if sig.Unsourced && sig.Outcome == OutcomeAnswered {
			st.counts[KindUnsourced]++
		}
		if sig.Outcome == OutcomeResearchTruncated || sig.ResearchTruncated {
			st.counts[KindResearchTruncated]++
		}
		if sig.Hedge {
			st.counts[KindHedge]++
		}
		if sig.DirectAmbiguous {
			st.counts[KindDirectAmbiguous]++
		}
		if sig.ChannelMismatch || ThemeKey(sig.Question) == ThemeKey(QuestionChannelMismatch) {
			st.counts[KindChannelMismatch]++
		}
		// A research follow-up is inherently slow (24 s in the live
		// meetings); its latency is kept on the signal as evidence but is
		// not a quality defect. Only a direct answer over the budget is
		// "slow".
		if slowMS > 0 && sig.AnswerMS > slowMS && sig.Source != SourceFixed {
			st.counts[KindSlow]++
		}
	}
	out := make([]Candidate, 0, len(stats))
	for _, st := range stats {
		total := 0
		score := 0.0
		for k, n := range st.counts {
			total += n
			score += kindWeight[k] * float64(n)
		}
		if total < minEvidence {
			continue
		}
		c := Candidate{
			Theme: st.theme, Question: representativeQuestion(st.questions), Intent: dominant(st.intents), Mode: st.mode,
			Total: total, Counts: st.counts, Score: score, FirstSeen: st.first, LastSeen: st.last,
			Samples: samples(st.questions),
		}
		c.Recommendation = Recommend(c, st.sources)
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Theme < out[j].Theme
	})
	return out
}

// Recommend picks the fix class for a candidate from its evidence.
func Recommend(c Candidate, sources map[string]int) string {
	q := strings.ToLower(c.Question)
	if c.Counts[KindResearchTruncated] > 0 {
		return FixResearchPipeline
	}
	if c.Counts[KindDirectAmbiguous] > 0 {
		return FixAddDirectSource
	}
	if n := c.Counts[KindChannelMismatch]; n > 0 && c.Total == n {
		return FixPromptAck
	}
	if looksDirectSource(q) && (c.Counts[KindGap] > 0 || c.Counts[KindUnsourced] > 0 || c.Counts[KindRepeated] > 0) {
		return FixAddDirectSource
	}
	slow := c.Counts[KindSlow]
	knowledge := c.Counts[KindGap] + c.Counts[KindUnsourced]
	reask := c.Counts[KindRepeated] + c.Counts[KindCorrected]
	switch {
	case slow > 0 && slow*2 >= c.Total:
		return FixLatency
	case c.Counts[KindHedge] > 0 && knowledge == 0:
		return FixPromptAck
	case knowledge == 0 && reask > 0 && len(sources) == 1 && sources[SourceModel] > 0:
		return FixPromptAck
	default:
		return FixAddKnowledge
	}
}

// FixText is the recommendation's full sentence.
func FixText(fix string) string {
	if t := fixText[fix]; t != "" {
		return t
	}
	return fixText[FixAddKnowledge]
}

// looksDirectSource reports whether a question names a live fact a keyless
// direct source answers.
func looksDirectSource(q string) bool {
	for _, p := range []string{"weather", "forecast", "temperature", "latest release", "latest version", "current version", "who is ", "what is "} {
		if strings.Contains(q, p) {
			return true
		}
	}
	return false
}

func representativeQuestion(counts map[string]int) string {
	best, n := "", -1
	for q, c := range counts {
		if c > n || (c == n && q < best) {
			best, n = q, c
		}
	}
	return best
}

func samples(counts map[string]int) []string {
	type qc struct {
		q string
		n int
	}
	list := make([]qc, 0, len(counts))
	for q, n := range counts {
		list = append(list, qc{q, n})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].q < list[j].q
	})
	var out []string
	for _, x := range list {
		if len(out) == MaxSamples {
			break
		}
		out = append(out, x.q)
	}
	return out
}

func dominant(counts map[string]int) string {
	best, n := "", -1
	for k, c := range counts {
		if c > n || (c == n && k < best) {
			best, n = k, c
		}
	}
	if best == "" {
		return IntentQuestion
	}
	return best
}
