package github

import (
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/issueshape"
	"github.com/hivecommons/hive/pkg/issuetier"
	"github.com/hivecommons/hive/pkg/standby"
)

// issues.write_for_floor_tier on the issue relay: the tier marker and the
// missing-parts note. The text and the heuristics live in pkg/issuetier;
// this file decides which requests they apply to.
//
// The relay ALWAYS files the issue. Agents file through `gh issue create`,
// which returns before the relay runs, and most policies never read the
// result file, so a refusal here would lose the finding. Nothing in this
// file can refuse, hold or drop a request: it only adds text to the body of
// a genuinely new issue, after createIssue has made its exact-title,
// rejected-twin and consolidation decisions (CreateIssueRequest.NewIssueBody).
// It adds no label that routes work, and never reads or writes a lane floor
// or the owner's item-tier list except through the resolver's read of the
// floor.

// issueTierState is the Client's issues.write_for_floor_tier state.
type issueTierState struct {
	resolver atomic.Pointer[issuetier.Resolver]
}

// SetIssueTierResolver installs the resolver for issues.write_for_floor_tier.
// It is read on every request, so turning the switch on or off applies to
// the next request. Nil (the default) leaves filing unchanged.
func (c *Client) SetIssueTierResolver(r *issuetier.Resolver) {
	if c == nil {
		return
	}
	c.issueTier.resolver.Store(r)
}

// floorTierWorkItem reports whether a request is an agent-written work item
// for contributors, the only kind of issue the marker and the note apply
// to. Not in scope: anything with no filing agent (a person), decision
// questions and owner steps, an issue the agent claims for itself, trackers
// (by label, marker or keep-open text), self-reports, and advisories such as
// a dedupe checklist.
func floorTierWorkItem(req IssueRequest) bool {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind != "" && kind != "issue" {
		return false
	}
	if strings.TrimSpace(req.Agent) == "" || req.NeedsDecision || req.OwnerStep != nil || req.Claim {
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

// floorTierNoteExemptSegments are label names (whole, or a whole "/"
// segment) that mark work that is not mechanical code work: security
// findings, roadmap items, RFCs and epics. Such an issue still records its
// tier, but gets no missing-parts note.
var floorTierNoteExemptSegments = map[string]bool{
	"security": true,
	"roadmap":  true,
	"rfc":      true,
	"epic":     true,
}

// floorTierSeverityRE matches a critical or high severity label:
// severity/critical, severity:high, sev-high and the like.
var floorTierSeverityRE = regexp.MustCompile(`^(?:severity|sev)[/:_ -]?(?:critical|high)$`)

// floorTierNoteExempt reports whether an issue's labels exempt it from the
// missing-parts note.
func floorTierNoteExempt(labels []string) bool {
	for _, label := range labels {
		l := strings.ToLower(strings.TrimSpace(label))
		if l == "" {
			continue
		}
		if floorTierSeverityRE.MatchString(l) {
			return true
		}
		for _, seg := range strings.Split(l, "/") {
			if floorTierNoteExemptSegments[seg] {
				return true
			}
		}
	}
	return false
}

// floorTierVerdict is what the relay adds to one issue request.
type floorTierVerdict struct {
	// InScope: the switch is on and the request is a work item.
	InScope bool
	Tier    standby.Tier
	Lane    string
	// Missing is the parts the note names; empty when nothing is missing or
	// the labels exempt the issue from the note.
	Missing []issuetier.Part
}

// floorTierFilingVerdict works out the marker and the note for an issue
// request. It never refuses anything.
func (c *Client) floorTierFilingVerdict(req IssueRequest) floorTierVerdict {
	if c == nil {
		return floorTierVerdict{}
	}
	r := c.issueTier.resolver.Load()
	if !r.Enabled() || !floorTierWorkItem(req) {
		return floorTierVerdict{}
	}
	target := r.TargetFor(issueshape.AgentIssueTitle(req.Agent, req.Title), req.Labels)
	v := floorTierVerdict{InScope: true, Tier: target.Tier, Lane: target.Lane}
	if !floorTierNoteExempt(req.Labels) {
		v.Missing = issuetier.MissingParts(req.Body)
	}
	return v
}

// newIssueBody is CreateIssueRequest.NewIssueBody for the verdict, or nil
// when the request is out of scope. It runs only for a genuinely new issue:
// the note, when parts are missing, then the tier marker.
func (v floorTierVerdict) newIssueBody() func(string) string {
	if !v.InScope {
		return nil
	}
	return func(body string) string {
		if note := issuetier.MissingNote(v.Missing); note != "" {
			body = strings.TrimRight(body, "\n") + "\n\n" + note
		}
		return issuetier.WithMarker(body, v.Tier, v.Lane)
	}
}

// missingLabels names the missing parts for a log line or an audit pair.
func (v floorTierVerdict) missingLabels() string {
	labels := make([]string, 0, len(v.Missing))
	for _, p := range v.Missing {
		labels = append(labels, string(p))
	}
	return strings.Join(labels, ",")
}

// recordFloorTierIncomplete audits and logs a new work item filed with the
// missing-parts note.
func (c *Client) recordFloorTierIncomplete(req IssueRequest, meta InvocationMeta, number int, v floorTierVerdict) {
	if c == nil || !v.InScope || len(v.Missing) == 0 {
		return
	}
	c.recordWriteAudit(AuditActionAgentIssueFloorTierIncomplete, meta,
		WriteTarget{Repo: req.Repo, Number: number},
		"tier", v.Tier.String(), "lane", v.Lane, "missing", v.missingLabels())
	if c.logger != nil {
		c.logger.Info("issue-request watcher: work item filed with a missing-parts note for a weaker model",
			slog.String("repo", req.Repo), slog.Int("number", number), slog.String("agent", req.Agent),
			slog.String("tier", v.Tier.String()), slog.String("lane", v.Lane),
			slog.String("missing", v.missingLabels()))
	}
}
