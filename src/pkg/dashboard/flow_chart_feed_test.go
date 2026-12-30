package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const flowTestMeasure = `{"repo":"o/r","branch":"main","since":"2026-12-28T12:00:00Z","until":"2026-12-29T12:00:00Z","runs":40,"total_minutes":110,
 "job_sinks":[{"name":"go","workflow":"Tests","total_minutes":60,"cancelled_minutes":15,"jobs":4},{"name":"go","workflow":"Lint","total_minutes":30,"cancelled_minutes":0,"jobs":1},
 {"name":"x","workflow":"Lint","total_minutes":10,"cancelled_minutes":99,"jobs":1}],"minutes_basis":{"estimated_runs":3}}`

func TestReadBuzzsawMinutes(t *testing.T) {
	charts, err := readBuzzsawMinutes([]byte(flowTestMeasure))
	if err != nil || len(charts) != 1 {
		t.Fatalf("%d charts, %v", len(charts), err)
	}
	c := charts[0]
	checkFlow(t, c)
	if err := checkFlowChart(c); err != nil {
		t.Error(err)
	}
	got := flowPaths(c)
	if len(got) != 4 || got["Tests > go > Ran to the end"] != 45 || got["Tests > go > Cancelled"] != 15 || got["Lint > go > Ran to the end"] != 30 || got["Lint > x > Cancelled"] != 10 {
		t.Errorf("paths = %v", got)
	}
	if c.Headline != "100 CI minutes in 24 hours, of which 25 went to jobs that were cancelled, 25%." {
		t.Errorf("headline = %s", c.Headline)
	}
	if len(c.Coverage) != 1 || c.Coverage[0].Known != 100 || c.Coverage[0].Total != 110 || len(c.Notes) != 1 || !strings.HasPrefix(c.Notes[0], "3 of 40 runs") {
		t.Errorf("coverage %+v, notes %v", c.Coverage, c.Notes)
	}
	if charts, err = readBuzzsawMinutes([]byte(`{"repo":"o/r"}`)); err != nil || len(charts[0].Paths) != 0 || charts[0].Headline == "" {
		t.Errorf("nothing measured: %+v, %v", charts, err)
	}
	for _, bad := range []string{"", "[]", `{"error":"no"}`} {
		if _, err := readBuzzsawMinutes([]byte(bad)); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

func flowOutsideChart() FlowChart {
	return FlowChart{ID: "x", Title: "T", Unit: "u", Units: "us", Headline: "H", Caption: "C", Source: "S", Columns: []string{"a", "b"},
		Nodes: []FlowNode{{ID: "p", Label: "P", Tone: flowToneSource}, {ID: "q", Column: 1, Label: "Q", Tone: flowToneGood}},
		Paths: []FlowPath{{Nodes: []string{"p", "q"}, Value: 2}}}
}

func TestCheckFlowChart(t *testing.T) {
	if err := checkFlowChart(flowOutsideChart()); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(*FlowChart){
		"an id that is markup":        func(c *FlowChart) { c.ID = `x"]` },
		"no source":                   func(c *FlowChart) { c.Source = "" },
		"one column":                  func(c *FlowChart) { c.Columns = c.Columns[:1] },
		"an unknown tone":             func(c *FlowChart) { c.Nodes[0].Tone = "red" },
		"a node beyond the columns":   func(c *FlowChart) { c.Nodes[1].Column = 2 },
		"two nodes of one id":         func(c *FlowChart) { c.Nodes[1].ID = "p" },
		"a path to nowhere":           func(c *FlowChart) { c.Paths[0].Nodes = []string{"p", "z"} },
		"a path backwards":            func(c *FlowChart) { c.Paths[0].Nodes = []string{"q", "p"} },
		"a path of nothing":           func(c *FlowChart) { c.Paths[0].Value = 0 },
		"a negative path":             func(c *FlowChart) { c.Paths[0].Value = -1 },
		"more known than there is":    func(c *FlowChart) { c.Coverage = []FlowCoverage{{Known: 3, Total: 2, What: "w"}} },
		"a text without end":          func(c *FlowChart) { c.Notes = []string{strings.Repeat("x", flowMaxText+1)} },
		"more nodes than can be read": func(c *FlowChart) { c.Nodes = make([]FlowNode, flowMaxNodes+1) },
	} {
		c := flowOutsideChart()
		spoil(&c)
		if checkFlowChart(c) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestFlowFeeds(t *testing.T) {
	previous := flowFeedsPath
	flowFeedsPath = filepath.Join(t.TempDir(), "metrics", "flow-feeds.json")
	t.Cleanup(func() { flowFeedsPath = previous })
	const good = `{"charts":[{"id":"x","title":"T%d","unit":"u","units":"us","headline":"H","caption":"C","source":"S","columns":["a","b"],
 "nodes":[{"id":"p","column":0,"label":"P","tone":"source"},{"id":"q","column":1,"label":"Q","tone":"good"}],"paths":[{"nodes":["p","q"],"value":2}]}]}`
	reads, answer := 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads++
		if answer != "" {
			_, _ = fmt.Fprint(w, answer)
			return
		}
		_, _ = fmt.Fprintf(w, good, reads)
	}))
	defer srv.Close()
	feeds := []flowFeed{{id: "feed-1", url: srv.URL + "/flow", read: readFlowCharts}}
	now := flowTestNow
	f := &flowFeeds{inline: true}
	title := func(f *flowFeeds) string {
		charts := f.charts(feeds, now)
		if len(charts) != 1 {
			return fmt.Sprintf("%d charts", len(charts))
		}
		if charts[0].ID != "feed-1-x" || !charts[0].Fixed {
			t.Errorf("chart = %+v", charts[0])
		}
		return charts[0].Title
	}
	if got := title(f); got != "T1" {
		t.Fatalf("first = %s", got)
	}
	if got := title(f); got != "T1" || reads != 1 {
		t.Errorf("read again too soon: %s after %d reads", got, reads)
	}
	// After a restart the last answer is there without a read.
	if got := title(&flowFeeds{inline: true}); got != "T1" || reads != 1 {
		t.Errorf("after a restart: %s after %d reads", got, reads)
	}
	// A bad answer keeps the good one, and is not asked for at once again.
	now = now.Add(flowFeedRefresh)
	for _, answer = range []string{"no json", `{"charts":[{"id":"x"}]}`, strings.Repeat(" ", flowFeedMaxBody+1)} {
		before := reads
		if got := title(f); got != "T1" || reads != before+1 {
			t.Errorf("after a bad answer: %s, %d reads", got, reads-before)
		}
		if title(f); reads != before+1 {
			t.Error("asked again at once")
		}
		now = now.Add(flowFeedRetry)
	}
	answer = ""
	if got := title(f); got != fmt.Sprintf("T%d", reads) || got == "T1" {
		t.Errorf("after it recovered: %s", got)
	}
	// A feed that is no longer configured, or moved, shows nothing old.
	if got := f.charts(nil, now); len(got) != 0 {
		t.Errorf("without feeds: %+v", got)
	}
	srv.Close()
	feeds[0].url = srv.URL + "/other"
	now = now.Add(flowFeedRetry)
	if got := title(f); got != "0 charts" {
		t.Errorf("another address: %s", got)
	}
	if info, err := os.Stat(flowFeedsPath); err != nil || info.Mode().Perm() != flowFeedMode {
		t.Errorf("kept file: %v, %v", info, err)
	}
}

func TestFlowFeedList(t *testing.T) {
	t.Setenv(envBuzzsawURL, "")
	if got := flowFeedList(nil, flowTestNow); len(got) != 0 {
		t.Errorf("nothing configured: %+v", got)
	}
	t.Setenv(envBuzzsawURL, "http://buzzsaw.example:8088/")
	got := flowFeedList(nil, flowTestNow.Add(20*time.Minute))
	if len(got) != 1 || !strings.HasPrefix(got[0].url, "http://buzzsaw.example:8088/v1/measure?") || !strings.Contains(got[0].url, "until=2026-12-29T12%3A00%3A00Z") || !strings.Contains(got[0].url, "since=2026-12-28T12%3A00%3A00Z") {
		t.Fatalf("buzzsaw = %+v", got)
	}
	// Its window moves on; it is the same feed.
	if later := flowFeedList(nil, flowTestNow.Add(5*time.Hour)); !sameFlowFeed(got[0].url, later[0].url) || got[0].url == later[0].url {
		t.Error("a later window must be the same feed")
	}
}
