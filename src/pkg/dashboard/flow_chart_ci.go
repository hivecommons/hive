package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// Where the CI minutes go (hivecommons/hive#28383): Buzzsaw's measurement
// (GET /v1/measure of hivecommons/buzzsaw), put into the shape of a flow chart.

// buzzsawMinutesWindow is the time measured. A longer one makes Buzzsaw page
// through much more of GitHub.
const buzzsawMinutesWindow = 24 * time.Hour

const (
	flowColumnWorkflow = iota
	flowColumnJob
	flowColumnRan
)

var (
	flowRanDone      = FlowNode{ID: "done", Column: flowColumnRan, Label: "Ran to the end", Tone: flowToneGood, Definition: "The job finished, green or red."}
	flowRanCancelled = FlowNode{ID: "cancelled", Column: flowColumnRan, Label: "Cancelled", Tone: flowToneLost, Definition: "The job was cancelled before it finished, for example by a newer push. Its minutes gave no result."}
)

type buzzsawMeasure struct {
	Repo         string    `json:"repo"`
	Branch       string    `json:"branch"`
	Since        time.Time `json:"since"`
	Until        time.Time `json:"until"`
	Runs         int       `json:"runs"`
	TotalMinutes float64   `json:"total_minutes"`
	JobSinks     []struct {
		Name      string  `json:"name"`
		Workflow  string  `json:"workflow"`
		Minutes   float64 `json:"total_minutes"`
		Cancelled float64 `json:"cancelled_minutes"`
		Jobs      int     `json:"jobs"`
	} `json:"job_sinks"`
	Basis *struct {
		EstimatedRuns int `json:"estimated_runs"`
	} `json:"minutes_basis"`
}

func buzzsawMinutesFeed(b buzzsawConfig, now time.Time) flowFeed {
	until := now.UTC().Truncate(time.Hour)
	q := url.Values{"repo": {b.Repo}, "branch": {b.Branch}, "since": {until.Add(-buzzsawMinutesWindow).Format(time.RFC3339)}, "until": {until.Format(time.RFC3339)}}
	return flowFeed{id: "buzzsaw", url: b.BaseURL + "/v1/measure?" + q.Encode(), read: readBuzzsawMinutes}
}

func readBuzzsawMinutes(body []byte) ([]FlowChart, error) {
	var m buzzsawMeasure
	if err := json.Unmarshal(body, &m); err != nil || m.Repo == "" {
		return nil, errors.New("not a Buzzsaw measurement")
	}
	until := m.Until
	c := FlowChart{ID: "ci-minutes", Title: "Where the CI minutes go", Unit: "minute", Units: "minutes",
		Columns: []string{"Workflow", "Job", "What came of it"}, Nodes: []FlowNode{}, Paths: []FlowPath{},
		Caption: fmt.Sprintf("Runner minutes of CI jobs on the pull requests of %s (branch %s) between %s and %s (UTC).", m.Repo, nonEmpty(m.Branch, "any"), m.Since.UTC().Format("2 Jan 2006, 15:04"), m.Until.UTC().Format("2 Jan 2006, 15:04")),
		Source:  "Buzzsaw's measurement of the workflow runs on GitHub."}
	if !until.IsZero() {
		c.AsOf = &until
	}
	b := newFlowBuilder()
	total, cancelled := 0.0, 0.0
	for _, j := range m.JobSinks {
		workflow := nonEmpty(j.Workflow, "Workflow not named")
		from := FlowNode{ID: workflow, Column: flowColumnWorkflow, Label: workflow, Tone: flowToneSource, Definition: "All jobs of this workflow."}
		job := FlowNode{ID: workflow + "/" + j.Name, Column: flowColumnJob, Label: nonEmpty(j.Name, "Job not named"), Tone: flowToneSource, Definition: fmt.Sprintf("Ran %s in the workflow %s.", flowCount(j.Jobs, "time", "times"), workflow)}
		lost := min(max(0, j.Cancelled), j.Minutes)
		if done := j.Minutes - lost; done > 0 {
			b.add(done, from, job, flowRanDone)
			total += done
		}
		if lost > 0 {
			b.add(lost, from, job, flowRanCancelled)
			total += lost
			cancelled += lost
		}
	}
	b.into(&c, map[int]string{flowColumnWorkflow: "workflows", flowColumnJob: "jobs"}, []FlowNode{flowRanDone, flowRanCancelled})
	if total == 0 {
		c.Headline = "No CI minutes measured in this time."
		return []FlowChart{c}, nil
	}
	c.Headline = fmt.Sprintf("%.0f CI minutes in %.0f hours, of which %.0f went to jobs that were cancelled, %.0f%%.", total, m.Until.Sub(m.Since).Hours(), cancelled, cancelled/total*100)
	if m.TotalMinutes >= total {
		c.Coverage = []FlowCoverage{{Known: total, Total: m.TotalMinutes, What: "are of a job that Buzzsaw names"}}
	}
	if m.Basis != nil && m.Basis.EstimatedRuns > 0 {
		c.Notes = []string{fmt.Sprintf("%d of %d runs are estimated: Buzzsaw timed each of them as one job, because reading all jobs would have cost too many GitHub requests.", m.Basis.EstimatedRuns, m.Runs)}
	}
	return []FlowChart{c}, nil
}
