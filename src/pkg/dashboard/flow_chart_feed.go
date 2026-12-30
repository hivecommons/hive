package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/config"
)

// Flow charts that another tool fills (hivecommons/hive#28383, format:
// src/docs/flow-chart-format.md). The owner names the addresses in
// dashboard.work_flow.feeds; Buzzsaw, once configured, is a feed by itself.
// A request never waits for one: it gets the last good answer, which is kept on
// disk, and starts the next read behind it. What comes from outside is checked
// (checkFlowChart) before it is kept.

// flowFeedsPath keeps the last good answer of every feed. A var for tests.
var flowFeedsPath = "/data/hive-metrics/flow-feeds.json"

const (
	flowFeedRefresh = time.Hour
	flowFeedRetry   = 10 * time.Minute
	flowFeedTimeout = 10 * time.Minute // Buzzsaw may have to page GitHub first
	flowFeedMaxBody = 1 << 20
	flowFeedMode    = 0o600
	// The bounds of a chart from outside.
	flowMaxCharts   = 6
	flowMinColumns  = 2
	flowMaxColumns  = 6
	flowMaxNodes    = 200
	flowMaxPaths    = 5000
	flowMaxText     = 600
	flowMaxSentence = 8 // coverage lines and notes
)

var flowChartID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// flowFeed is one place charts come from. read turns its answer into charts.
type flowFeed struct {
	id   string
	url  string
	read func([]byte) ([]FlowChart, error)
}

type flowFeedKept struct {
	At     time.Time   `json:"at"`
	URL    string      `json:"url"`
	Charts []FlowChart `json:"charts"`
}

// flowFeeds is the last good answer of each feed, by its id.
type flowFeeds struct {
	mu     sync.Mutex
	loaded bool
	kept   map[string]flowFeedKept
	tried  map[string]time.Time
	busy   map[string]bool
	client *http.Client
	// inline reads on the calling goroutine; tests use it.
	inline bool
}

// flowFeedList is the configured feeds.
func flowFeedList(cfg *config.Config, now time.Time) []flowFeed {
	var out []flowFeed
	if b, _ := loadBuzzsawConfig(); b.enabled() {
		out = append(out, buzzsawMinutesFeed(b, now))
	}
	for i, raw := range cfg.WorkFlowFeeds() {
		out = append(out, flowFeed{id: "feed-" + strconv.Itoa(i+1), url: raw, read: readFlowCharts})
	}
	return out
}

// charts is what the feeds said last, in their order.
func (f *flowFeeds) charts(feeds []flowFeed, now time.Time) []FlowChart {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.loaded {
		f.loaded, f.kept, f.tried, f.busy = true, map[string]flowFeedKept{}, map[string]time.Time{}, map[string]bool{}
		if data, err := os.ReadFile(filepath.Clean(flowFeedsPath)); err == nil {
			if json.Unmarshal(data, &f.kept) != nil || f.kept == nil {
				f.kept = map[string]flowFeedKept{}
			}
		}
	}
	var out []FlowChart
	for _, feed := range feeds {
		kept, ok := f.kept[feed.id]
		if due := !ok || now.Sub(kept.At) >= flowFeedRefresh || !sameFlowFeed(kept.URL, feed.url); due && !f.busy[feed.id] && now.Sub(f.tried[feed.id]) >= flowFeedRetry {
			f.tried[feed.id], f.busy[feed.id] = now, true
			if f.inline {
				f.mu.Unlock()
				f.refresh(feed, now)
				f.mu.Lock()
				kept, ok = f.kept[feed.id]
			} else {
				go f.refresh(feed, now)
			}
		}
		if ok && sameFlowFeed(kept.URL, feed.url) {
			out = append(out, kept.Charts...)
		}
	}
	return out
}

// sameFlowFeed compares two addresses without their query: Buzzsaw's names the
// window, which moves.
func sameFlowFeed(a, b string) bool {
	x, errX := url.Parse(a)
	y, errY := url.Parse(b)
	return errX == nil && errY == nil && x.Scheme == y.Scheme && x.Host == y.Host && x.Path == y.Path && x.Query().Get("repo") == y.Query().Get("repo") && x.Query().Get("branch") == y.Query().Get("branch")
}

func (f *flowFeeds) refresh(feed flowFeed, now time.Time) {
	charts, err := f.fetch(feed)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.busy[feed.id] = false
	if err != nil {
		slog.Warn("flow chart feed not read", "feed", feed.id, "error", err)
		return
	}
	f.kept[feed.id] = flowFeedKept{At: now, URL: feed.url, Charts: charts}
	data, err := json.Marshal(f.kept)
	if err == nil {
		err = errors.Join(os.MkdirAll(filepath.Dir(flowFeedsPath), 0o755), atomicfile.WriteFile(flowFeedsPath, data, flowFeedMode))
	}
	if err != nil {
		slog.Warn("flow chart feeds not kept", "error", err)
	}
}

func (f *flowFeeds) fetch(feed flowFeed) ([]FlowChart, error) {
	ctx, cancel := context.WithTimeout(context.Background(), flowFeedTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feed.url, nil)
	if err != nil {
		return nil, errors.New("bad address")
	}
	req.Header.Set("Accept", "application/json")
	client := f.client
	if client == nil {
		client = &http.Client{Timeout: flowFeedTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("connection failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, flowFeedMaxBody+1))
	if err != nil {
		return nil, errors.New("read failed")
	}
	if len(body) > flowFeedMaxBody {
		return nil, errors.New("the answer is too large")
	}
	charts, err := feed.read(body)
	if err != nil {
		return nil, err
	}
	if len(charts) > flowMaxCharts {
		return nil, fmt.Errorf("%d charts, at most %d", len(charts), flowMaxCharts)
	}
	for i := range charts {
		c := &charts[i]
		if err := checkFlowChart(*c); err != nil {
			return nil, fmt.Errorf("chart %d: %w", i+1, err)
		}
		// The section's filters do not reach outside, and its id must not be
		// one of the hive's own.
		c.ID, c.Fixed = feed.id+"-"+c.ID, true
	}
	return charts, nil
}

// readFlowCharts reads an answer in the documented format.
func readFlowCharts(body []byte) ([]FlowChart, error) {
	var dto FlowCharts
	if err := json.Unmarshal(body, &dto); err != nil {
		return nil, errors.New("not a flow chart document")
	}
	return dto.Charts, nil
}

// checkFlowChart refuses a chart that the page could not draw honestly.
func checkFlowChart(c FlowChart) error {
	if !flowChartID.MatchString(c.ID) {
		return errors.New("id must be lower-case letters, digits and dashes, at most 40")
	}
	texts := append([]string{c.Title, c.Unit, c.Units, c.Headline, c.Caption, c.Source}, c.Columns...)
	if slices.Contains(texts, "") {
		return errors.New("title, unit, units, headline, caption, source and column names are needed")
	}
	if len(c.Columns) < flowMinColumns || len(c.Columns) > flowMaxColumns {
		return fmt.Errorf("%d columns, want %d to %d", len(c.Columns), flowMinColumns, flowMaxColumns)
	}
	if len(c.Nodes) > flowMaxNodes || len(c.Paths) > flowMaxPaths || len(c.Coverage) > flowMaxSentence || len(c.Notes) > flowMaxSentence {
		return errors.New("too many nodes, paths, coverage lines or notes")
	}
	column := map[string]int{}
	for _, n := range c.Nodes {
		if _, twice := column[n.ID]; twice || n.ID == "" || n.Label == "" || n.Column < 0 || n.Column >= len(c.Columns) {
			return fmt.Errorf("node %q needs its own id, a label and a column of the chart", n.ID)
		}
		if !slices.Contains([]string{flowToneSource, flowToneGood, flowToneWaiting, flowToneLost, flowToneOther}, n.Tone) {
			return fmt.Errorf("node %q has no known tone", n.ID)
		}
		column[n.ID] = n.Column
		texts = append(texts, n.ID, n.Label, n.Definition)
	}
	for i, p := range c.Paths {
		last := -1
		for _, id := range p.Nodes {
			at, ok := column[id]
			if !ok || at <= last {
				return fmt.Errorf("path %d must name nodes of the chart from left to right", i+1)
			}
			last = at
		}
		if len(p.Nodes) == 0 || !(p.Value > 0) || math.IsInf(p.Value, 0) {
			return fmt.Errorf("path %d needs nodes and a value above 0", i+1)
		}
	}
	for _, v := range c.Coverage {
		if !(v.Known >= 0 && v.Total >= v.Known) || math.IsInf(v.Total, 0) || v.What == "" {
			return errors.New("coverage needs known, total and what, and known within total")
		}
		texts = append(texts, v.What, v.Of)
	}
	for _, text := range append(texts, c.Notes...) {
		if len(text) > flowMaxText {
			return fmt.Errorf("a text is longer than %d bytes", flowMaxText)
		}
	}
	return nil
}
