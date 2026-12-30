package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The flow charts under "Where the work went" in the Throughput section
// (hivecommons/hive#28355). Each answers one question about the factory from
// records the hive already keeps, in one shape (FlowChart) that one script
// draws (static/flow-charts.js). A chart is a builder in flowCharts; it reads
// flowInputs, makes no GitHub request, and says what it could not attribute.

const (
	// Tones are the meanings a band can have. They are the colours of the
	// "Where the work went" chart and there are no others.
	flowToneSource  = "source"
	flowToneGood    = "good"
	flowToneWaiting = "waiting"
	flowToneLost    = "lost"
	flowToneOther   = "other"

	// flowNamedMax is how many agents, models and the like a column names; the
	// rest share one band.
	flowNamedMax = 8
	flowRestID   = "rest"
	// flowCacheMax bounds the answers kept, one per selection.
	flowCacheMax = 32
)

// FlowChart is one chart: things that pass through columns from left to right.
// Nothing in it is specific to the hive, so any tool can fill it. The size of a
// node is not stated: it is the sum of the paths through it, so a chart cannot
// contradict itself.
type FlowChart struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Unit and Units name what is counted: "pull request", "pull requests".
	Unit    string     `json:"unit"`
	Units   string     `json:"units"`
	Columns []string   `json:"columns"`
	Nodes   []FlowNode `json:"nodes"`
	Paths   []FlowPath `json:"paths"`
	// Headline is the chart in one sentence, Caption what it counts and Source
	// the records it is drawn from.
	Headline string         `json:"headline"`
	Caption  string         `json:"caption"`
	Source   string         `json:"source"`
	Coverage []FlowCoverage `json:"coverage,omitempty"`
	Notes    []string       `json:"notes,omitempty"`
	From     *time.Time     `json:"from,omitempty"`
	To       *time.Time     `json:"to,omitempty"`
	AsOf     *time.Time     `json:"as_of,omitempty"`
	// Fixed marks a chart with a time and a scope of its own, which the filters
	// of the section do not change: one that another tool fills.
	Fixed bool `json:"fixed,omitempty"`
}

// FlowNode is one band of one column (0 is the leftmost). A column shows its
// nodes in the order given.
type FlowNode struct {
	ID         string `json:"id"`
	Column     int    `json:"column"`
	Label      string `json:"label"`
	Tone       string `json:"tone"`
	Definition string `json:"definition,omitempty"`
}

// FlowPath is how much went one way: at most one node of each column, left to
// right.
type FlowPath struct {
	Nodes []string `json:"nodes"`
	Value float64  `json:"value"`
}

// FlowCoverage says how much of the total something is known for: "59 of 100
// pull requests have a known model".
type FlowCoverage struct {
	Known float64 `json:"known"`
	Total float64 `json:"total"`
	// Of is what Total counts when that is not the chart's own unit.
	Of   string `json:"of,omitempty"`
	What string `json:"what"`
}

// FlowCharts is the GET /api/flow-charts response.
type FlowCharts struct {
	Charts []FlowChart `json:"charts"`
}

// flowInputs is what a builder reads.
type flowInputs struct {
	Now, From, To time.Time
	Repos         []string
	Qualify       func(string) string
	// PRs is the attributed pull requests, open ones from the last enumeration
	// and closed ones from disk; PRsFrom is how far back that is complete, zero
	// for no limit.
	PRs     []ghpkg.PullRequest
	PRsFrom time.Time
	// OpenItems is the pull requests the live queue lists. One of them can
	// replace a pull request of PRs without being counted itself.
	OpenItems []ghpkg.PullRequest
	// Moves is every stage change since a while before From; MovesFrom is from
	// when on that is complete, zero without a record.
	Moves     []stagelabels.Move
	MovesFrom time.Time
	// Issues is what "Where the work went" reads, Runs the worker runs since a
	// while before From.
	Issues workFlowInputs
	Runs   []TaskRunRecord
	// Touches is what people did from the dashboard.
	Touches []flowTouch
	// HiveID is this hive's own login; a record the hive wrote about itself
	// is not a person's step (flow_chart_people.go).
	HiveID string
}

// flowCharts is every chart in the order the section shows them.
var flowCharts = []func(flowInputs) FlowChart{
	buildModelFlow,
	buildStageTimeFlow,
	buildReturnsFlow,
	buildExitsFlow,
	buildPeopleFlow,
}

func (in flowInputs) selected(repo string) bool {
	return len(in.Repos) == 0 || slices.ContainsFunc(in.Repos, func(r string) bool { return strings.EqualFold(r, in.Qualify(repo)) })
}

// period says the window in words.
func (in flowInputs) period() string {
	const day = "2 Jan 2006"
	return fmt.Sprintf("between %s and %s (UTC)", in.From.UTC().Format(day), in.To.Add(-time.Second).UTC().Format(day))
}

// flowBuilder collects paths.
type flowBuilder struct {
	nodes map[string]FlowNode
	paths map[string]*FlowPath
	total float64
}

func newFlowBuilder() *flowBuilder {
	return &flowBuilder{nodes: map[string]FlowNode{}, paths: map[string]*FlowPath{}}
}

// add sends value along nodes, which name their own columns.
func (b *flowBuilder) add(value float64, nodes ...FlowNode) {
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		n.ID = strconv.Itoa(n.Column) + ":" + n.ID
		ids[i] = n.ID
		b.nodes[n.ID] = n
	}
	key := strings.Join(ids, "\x00")
	if b.paths[key] == nil {
		b.paths[key] = &FlowPath{Nodes: ids}
	}
	b.paths[key].Value += value
	b.total += value
}

// into writes the nodes and paths to c. Columns named in ranked show their
// largest first and share one band past flowNamedMax; the others keep the order
// of fixed.
func (b *flowBuilder) into(c *FlowChart, ranked map[int]string, fixed []FlowNode) {
	size := map[string]float64{}
	for _, p := range b.paths {
		for _, id := range p.Nodes {
			size[id] += p.Value
		}
	}
	place := map[string]int{}
	for i, n := range fixed {
		place[strconv.Itoa(n.Column)+":"+n.ID] = i
	}
	nodes := make([]FlowNode, 0, len(b.nodes))
	for _, n := range b.nodes {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		x, y := nodes[i], nodes[j]
		if x.Column != y.Column {
			return x.Column < y.Column
		}
		if ranked[x.Column] != "" {
			// What is not known goes last, whatever its size.
			if (x.Tone == flowToneOther) != (y.Tone == flowToneOther) {
				return y.Tone == flowToneOther
			}
			if size[x.ID] != size[y.ID] {
				return size[x.ID] > size[y.ID]
			}
			return x.ID < y.ID
		}
		return place[x.ID] < place[y.ID]
	})
	rename := map[string]string{}
	named := map[int]int{}
	for _, n := range nodes {
		what := ranked[n.Column]
		if what == "" || n.Tone == flowToneOther {
			c.Nodes = append(c.Nodes, n)
			continue
		}
		if named[n.Column]++; named[n.Column] <= flowNamedMax {
			c.Nodes = append(c.Nodes, n)
			continue
		}
		rest := strconv.Itoa(n.Column) + ":" + flowRestID
		if named[n.Column] == flowNamedMax+1 {
			c.Nodes = append(c.Nodes, FlowNode{ID: rest, Column: n.Column, Label: "Other " + what, Tone: n.Tone, Definition: "The smaller ones together."})
		}
		rename[n.ID] = rest
	}
	merged := map[string]*FlowPath{}
	for _, p := range b.paths {
		ids := make([]string, len(p.Nodes))
		for i, id := range p.Nodes {
			ids[i] = nonEmpty(rename[id], id)
		}
		key := strings.Join(ids, "\x00")
		if merged[key] == nil {
			merged[key] = &FlowPath{Nodes: ids}
		}
		merged[key].Value += p.Value
	}
	for _, p := range merged {
		c.Paths = append(c.Paths, *p)
	}
	sort.Slice(c.Paths, func(i, j int) bool {
		if c.Paths[i].Value != c.Paths[j].Value {
			return c.Paths[i].Value > c.Paths[j].Value
		}
		return strings.Join(c.Paths[i].Nodes, " ") < strings.Join(c.Paths[j].Nodes, " ")
	})
}

// flowCount writes a count and its noun: "1 pull request".
func flowCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func flowPercent(n, of int) string {
	if of == 0 {
		return "0%"
	}
	return strconv.Itoa((n*100+of/2)/of) + "%"
}

// flowChartsCache holds answers per selection. The mutex is held while one is
// computed, so several open tabs cost one computation.
type flowChartsCache struct {
	mu   sync.Mutex
	byID map[string]flowChartsCached
}

// throughputFlowCaches is the answers of the section's flow charts.
type throughputFlowCaches struct {
	workFlowCache
	charts flowChartsCache
	feeds  flowFeeds
}

type flowChartsCached struct {
	at  time.Time
	dto FlowCharts
}

// handleFlowCharts serves GET /api/flow-charts: the same hours=, from=, to= and
// repo= as /api/work-flow, so the section has one set of filters.
func (s *Server) handleFlowCharts(w http.ResponseWriter, r *http.Request) {
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	now := time.Now().UTC()
	q, err := parseWorkFlowQuery(r.URL.Query(), cfg.WorkFlowWindowHours(), now)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.workFlow.charts.mu.Lock()
	defer s.workFlow.charts.mu.Unlock()
	id := q.id()
	if c, ok := s.workFlow.charts.byID[id]; ok && now.Sub(c.at) < cfg.WorkFlowCacheTTL() {
		jsonResponse(w, c.dto)
		return
	}
	in := s.flowInputs(r.Context(), q, now)
	dto := FlowCharts{Charts: make([]FlowChart, 0, len(flowCharts))}
	for _, build := range flowCharts {
		c := build(in)
		c.From, c.To, c.AsOf = &in.From, &in.To, &in.Now
		dto.Charts = append(dto.Charts, c)
	}
	dto.Charts = append(dto.Charts, s.workFlow.feeds.charts(flowFeedList(cfg, now), now)...)
	if s.workFlow.charts.byID == nil || len(s.workFlow.charts.byID) >= flowCacheMax {
		s.workFlow.charts.byID = map[string]flowChartsCached{}
	}
	s.workFlow.charts.byID[id] = flowChartsCached{at: now, dto: dto}
	jsonResponse(w, dto)
}

// flowInputs gathers the records, all of them in memory or on disk.
func (s *Server) flowInputs(ctx context.Context, q workFlowQuery, now time.Time) flowInputs {
	in := flowInputs{Now: now, From: q.From, To: q.To, Repos: q.Repos, Qualify: s.mergedRepoQualifier(), HiveID: s.delegateHiveID()}
	if q.Hours > 0 {
		in.From, in.To = now.Add(-time.Duration(q.Hours)*time.Hour), now
	}
	var cov ghpkg.AttributedPRCoverage
	actionable := s.lastActionableForPRModels()
	in.PRs, cov = s.prModelsAttributedPRs(actionable)
	in.OpenItems = actionable.PRs.Items
	if !cov.Full {
		in.PRsFrom = cov.Since
	}
	in.Moves, in.MovesFrom = s.stageStoreOrShared().Moves(in.From.Add(-flowMovesBefore))
	in.Issues = s.workFlowInputs(ctx, now)
	// Without the runs a chart loses who gave up, not what ended.
	in.Runs, _ = readTaskRunRecordsSince(s.effectiveModelTaskRunLogPath(), in.From.Add(-flowRunsBefore).UTC().Format(time.RFC3339))
	in.Touches = s.flowTouches()
	return in
}
