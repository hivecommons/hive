package scheduler

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// verdictGateWithholding is a gate source whose gate withholds the numbers
// in withhold, and counts how often a build asked for it.
func verdictGateWithholding(builds *int, withhold ...int) func() IssueVerdictGate {
	return func() IssueVerdictGate {
		*builds++
		return func(issue github.Issue) (string, bool) {
			for _, n := range withhold {
				if issue.Number == n {
					return "handed to the closer", true
				}
			}
			return "", false
		}
	}
}

// hivecommons/hive#28659: an implementing kick leaves out the issues the one
// verdict does not hand to a contributor, as the contributor lanes do.
func TestWithoutVerdictWithheldIssuesDropsForImplementingKick(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	builds := 0
	s.SetIssueVerdictGate(verdictGateWithholding(&builds, 2))
	issues := []github.Issue{{Repo: "calm", Number: 1}, {Repo: "calm", Number: 2}, {Repo: "calm", Number: 3}}
	got := churnIssueNumbers(s.withoutVerdictWithheldIssues("worker", issues))
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("withoutVerdictWithheldIssues = %v, want [1 3]", got)
	}
	if builds != 1 {
		t.Fatalf("gate built %d times for one kick, want 1", builds)
	}
}

// A kick that cannot open pull requests is not the verdict's contributor:
// it keeps every issue and never asks for the gate.
func TestWithoutVerdictWithheldIssuesKeepsNonImplementingKick(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	builds := 0
	s.SetIssueVerdictGate(verdictGateWithholding(&builds, 2))
	issues := []github.Issue{{Repo: "calm", Number: 1}, {Repo: "calm", Number: 2}}
	if got := churnIssueNumbers(s.withoutVerdictWithheldIssues("scanner", issues)); len(got) != 2 {
		t.Fatalf("a non-implementing kick must keep every issue, got %v", got)
	}
	if builds != 0 {
		t.Fatalf("gate built %d times for a non-implementing kick, want 0", builds)
	}
}

// With no gate installed, or a source that answers nothing (legacy), every
// issue stays.
func TestWithoutVerdictWithheldIssuesNoGateKeepsAll(t *testing.T) {
	s := newCIPressureScheduler(config.CIPressureModeOff)
	issues := []github.Issue{{Repo: "calm", Number: 1}, {Repo: "calm", Number: 2}}
	if got := churnIssueNumbers(s.withoutVerdictWithheldIssues("worker", issues)); len(got) != 2 {
		t.Fatalf("with no gate every issue must stay, got %v", got)
	}
	s.SetIssueVerdictGate(func() IssueVerdictGate { return nil })
	if got := churnIssueNumbers(s.withoutVerdictWithheldIssues("worker", issues)); len(got) != 2 {
		t.Fatalf("with a nil gate every issue must stay, got %v", got)
	}
}
