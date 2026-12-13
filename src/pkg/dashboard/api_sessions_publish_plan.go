package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// Structured plan publish (hivecommons/hive#23567). A hand-over may carry a
// plan in place of children: the hive files only the RFC, appends the plan
// to its body as a machine-readable section, and leaves the children for
// the release path (#23568) to file from that section.
//
// The plan is written in the same package that parses it back
// (pkg/spekmarker), and this file only translates between the crux wire
// shape and that package while validating the same rules the session-side
// parser enforces.

// sessionPublishPlanTask mirrors crux.UserSessionPublishPlanTask.
type sessionPublishPlanTask struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	DependsOn  []string `json:"depends_on,omitempty"`
	Acceptance []string `json:"acceptance,omitempty"`
}

// planTasksFromRequest validates the wire plan and returns it in the
// RFC-body shape.
func planTasksFromRequest(plan []sessionPublishPlanTask) ([]spekmarker.PlanTask, error) {
	if len(plan) == 0 {
		return nil, nil
	}
	wire := make([]crux.UserSessionPublishPlanTask, len(plan))
	for i, task := range plan {
		wire[i] = crux.UserSessionPublishPlanTask{
			ID: task.ID, Title: task.Title, Body: task.Body,
			DependsOn: task.DependsOn, Acceptance: task.Acceptance,
		}
	}
	if err := crux.ValidateUserSessionPublishPlan(wire); err != nil {
		return nil, err
	}
	tasks := make([]spekmarker.PlanTask, len(wire))
	for i, task := range wire {
		tasks[i] = spekmarker.PlanTask{
			ID:         strings.TrimSpace(task.ID),
			Title:      strings.TrimSpace(task.Title),
			Body:       strings.TrimSpace(task.Body),
			DependsOn:  append([]string(nil), task.DependsOn...),
			Acceptance: append([]string(nil), task.Acceptance...),
		}
	}
	return tasks, nil
}

// appendSessionPublishPlan renders the RFC body with the plan section
// appended after the session's own text. The plan is hive-authored, so it
// is not run through marker neutralisation; task text is JSON-encoded and
// cannot emit an HTML comment or close the fence.
//
// The RFC must carry a valid `spek:publish` umbrella marker: without it
// the hive could not keep the RFC itself out of agent work. The marker is
// parsed and re-rendered from its validated fields, so session text cannot
// smuggle anything else through it.
func appendSessionPublishPlan(rfc sessionPublishIssue, tasks []spekmarker.PlanTask) (sessionPublishIssue, error) {
	marker, ok := spekmarker.Parse(rfc.Body)
	if !ok || !marker.IsUmbrella() {
		return sessionPublishIssue{}, fmt.Errorf("rfc.body must carry a spek:publish umbrella marker (no task=) when a plan is published")
	}
	canonical, ok := spekmarker.RenderMarker(marker)
	if !ok {
		return sessionPublishIssue{}, fmt.Errorf("rfc.body carries a spek:publish marker the hive cannot re-render")
	}
	start, end, raw := findSessionUmbrellaMarker(rfc.Body)
	if raw == "" {
		return sessionPublishIssue{}, fmt.Errorf("rfc.body carries a spek:publish marker the hive cannot re-render")
	}
	section, ok := spekmarker.FormatPlan(tasks)
	if !ok {
		return sessionPublishIssue{}, fmt.Errorf("the plan could not be rendered")
	}
	// The marker is hive-validated and kept as the last line; everything
	// else the session wrote is neutralised, exactly as on the legacy path.
	// The plan goes before the marker so the marker keeps the final-line
	// position spektacular's contract gives it.
	text := neutraliseSessionPublishMarkers(rfc.Body[:start]) + neutraliseSessionPublishMarkers(rfc.Body[end:])
	body := section + "\n\n" + canonical
	if trimmed := strings.TrimRight(text, "\n"); trimmed != "" {
		body = trimmed + "\n\n" + body
	}
	if len(body) > sessionPublishMaxBodyBytes {
		return sessionPublishIssue{}, fmt.Errorf("rfc.body with its plan is larger than %d bytes", sessionPublishMaxBodyBytes)
	}
	rfc.Body = body
	return rfc, nil
}

// findSessionUmbrellaMarker returns the byte span and raw spelling of the
// first `<!-- spek:publish ... -->` marker Parse accepts and RenderMarker
// can re-render. It walks markers the way Parse does, so a malformed marker
// before the valid one is skipped rather than splitting the wrong span.
func findSessionUmbrellaMarker(body string) (start, end int, raw string) {
	const prefix = "<!-- spek:publish"
	offset := 0
	for {
		i := strings.Index(body[offset:], prefix)
		if i < 0 {
			return 0, 0, ""
		}
		start = offset + i
		j := strings.Index(body[start+len(prefix):], "-->")
		if j < 0 {
			return 0, 0, ""
		}
		end = start + len(prefix) + j + len("-->")
		if m, ok := spekmarker.Parse(body[start:end]); ok {
			if _, rendered := spekmarker.RenderMarker(m); rendered {
				return start, end, body[start:end]
			}
		}
		offset = end
	}
}
