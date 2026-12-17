package github

import (
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/issuewriting"
)

// issues.write_for_floor_tier on the issue relay: the models marker and the
// missing-parts note. The text and the heuristics live in pkg/issuewriting;
// this file decides which requests they apply to.
//
// The relay ALWAYS files the issue. Agents file through `gh issue create`,
// which returns before the relay runs, and most policies never read the
// result file, so a refusal here would lose the finding. Nothing in this
// file can refuse, hold or drop a request: it only adds text to the body of
// a genuinely new issue, after createIssue has made its exact-title,
// rejected-twin and consolidation decisions (CreateIssueRequest.NewIssueBody).
// It adds no label that routes work and reads no standby setting.

// issueWritingState is the Client's issues.write_for_floor_tier state.
type issueWritingState struct {
	resolver atomic.Pointer[issuewriting.Resolver]
}

// SetIssueWritingResolver installs the resolver for
// issues.write_for_floor_tier. It is read on every request, so turning the
// switch on or off applies to the next request. Nil (the default) leaves
// filing unchanged.
func (c *Client) SetIssueWritingResolver(r *issuewriting.Resolver) {
	if c == nil {
		return
	}
	c.issueWriting.resolver.Store(r)
}

// issueWritingWorkItem reports whether a request is an agent-written work item
// for contributors, the only kind of issue the marker and the note apply
// to. Not in scope: anything with no filing agent (a person), decision
// questions and owner steps, an issue the agent claims for itself, trackers
// (by label, marker or keep-open text), self-reports, and advisories such as
// a dedupe checklist.
func issueWritingWorkItem(req IssueRequest) bool {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind != "" && kind != "issue" {
		return false
	}
	if strings.TrimSpace(req.Agent) == "" || req.NeedsDecision || req.OwnerStep != nil || req.Claim || gfi.ValidReadyBranch(strings.TrimSpace(req.ReadyBranch)) || gfi.ReadyBranch(req.Body) != "" {
		return false
	}
	for _, label := range req.Labels {
		switch strings.ToLower(strings.TrimSpace(label)) {
		case gfi.TrackingLabel, fleetreport.LabelSelfReport:
			return false
		}
	}
	if _, tracking := gfi.TrackingReason(req.Title, req.Labels, req.Body); tracking {
		return false
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.Title)), strings.TrimSpace(fleetreport.SelfReportTitlePrefix)) {
		return false
	}
	if strings.Contains(req.Body, dedupeChecklistMarkerPrefix) || IssueAdvisoryFromBody(req.Body) != nil {
		return false
	}
	return true
}

// issueWritingNoteExemptSegments are label names (whole, or a whole "/"
// segment) that mark work that is not mechanical code work: security
// findings, roadmap items, RFCs and epics. Such an issue still records the
// models it was written for, but gets no missing-parts note.
var issueWritingNoteExemptSegments = map[string]bool{
	"security": true,
	"roadmap":  true,
	"rfc":      true,
	"epic":     true,
}

// issueWritingSeverityRE matches a critical or high severity label:
// severity/critical, severity:high, sev-high and the like.
var issueWritingSeverityRE = regexp.MustCompile(`^(?:severity|sev)[/:_ -]?(?:critical|high)$`)

// issueWritingNoteExempt reports whether an issue's labels exempt it from the
// missing-parts note.
func issueWritingNoteExempt(labels []string) bool {
	for _, label := range labels {
		l := strings.ToLower(strings.TrimSpace(label))
		if l == "" {
			continue
		}
		if issueWritingSeverityRE.MatchString(l) {
			return true
		}
		for _, seg := range strings.Split(l, "/") {
			if issueWritingNoteExemptSegments[seg] {
				return true
			}
		}
	}
	return false
}

// issueWritingVerdict is what the relay adds to one issue request.
type issueWritingVerdict struct {
	// InScope: the switch is on and the request is a work item.
	InScope bool
	// Models is the recent contributor model list the marker records.
	Models issuewriting.ModelList
	// Missing is the parts the note names; empty when nothing is missing or
	// the labels exempt the issue from the note.
	Missing []issuewriting.Part
}

// issueWritingFilingVerdict works out the marker and the note for an issue
// request. It never refuses anything.
func (c *Client) issueWritingFilingVerdict(req IssueRequest) issueWritingVerdict {
	if c == nil {
		return issueWritingVerdict{}
	}
	r := c.issueWriting.resolver.Load()
	if !r.Enabled() || !issueWritingWorkItem(req) {
		return issueWritingVerdict{}
	}
	v := issueWritingVerdict{InScope: true, Models: r.Models()}
	if !issueWritingNoteExempt(req.Labels) {
		v.Missing = issuewriting.MissingParts(req.Body)
	}
	return v
}

// newIssueBody is CreateIssueRequest.NewIssueBody for the verdict, or nil
// when the request is out of scope. It runs only for a genuinely new issue:
// the note, when parts are missing, then the models marker.
func (v issueWritingVerdict) newIssueBody() func(string) string {
	if !v.InScope {
		return nil
	}
	return func(body string) string {
		if note := issuewriting.MissingNote(v.Missing); note != "" {
			body = strings.TrimRight(body, "\n") + "\n\n" + note
		}
		return issuewriting.WithMarker(body, v.Models)
	}
}

// missingLabels names the missing parts for a log line or an audit pair.
func (v issueWritingVerdict) missingLabels() string {
	labels := make([]string, 0, len(v.Missing))
	for _, p := range v.Missing {
		labels = append(labels, string(p))
	}
	return strings.Join(labels, ",")
}

// modelTokens names the models the issue was written for, exactly as the
// marker does, for a log line or an audit pair.
func (v issueWritingVerdict) modelTokens() string {
	return issuewriting.MarkerValue(v.Models)
}

// recordIssueWritingIncomplete audits and logs a new work item filed with the
// missing-parts note.
func (c *Client) recordIssueWritingIncomplete(req IssueRequest, meta InvocationMeta, number int, v issueWritingVerdict) {
	if c == nil || !v.InScope || len(v.Missing) == 0 {
		return
	}
	c.recordWriteAudit(AuditActionAgentIssueWritingIncomplete, meta,
		WriteTarget{Repo: req.Repo, Number: number},
		"models", v.modelTokens(), "missing", v.missingLabels())
	if c.logger != nil {
		c.logger.Info("issue-request watcher: work item filed with a missing-parts note for a weaker model",
			slog.String("repo", req.Repo), slog.Int("number", number), slog.String("agent", req.Agent),
			slog.String("models", v.modelTokens()), slog.String("missing", v.missingLabels()))
	}
}
