package crux

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidateUserSessionPublishPlanAcceptsDAG(t *testing.T) {
	plan := []UserSessionPublishPlanTask{
		{ID: "t1", Title: "Setup", Body: "Initial setup.", Acceptance: []string{"builds cleanly"}},
		{ID: "t2", Title: "Left branch", Body: "Left.", DependsOn: []string{"t1"}},
		{ID: "t3", Title: "Right branch", Body: "Right.", DependsOn: []string{"t1"}},
		{ID: "t4", Title: "Join", Body: "Combine.", DependsOn: []string{"t2", "t3"}, Acceptance: []string{"all green", "docs updated"}},
	}
	if err := ValidateUserSessionPublishPlan(plan); err != nil {
		t.Fatalf("ValidateUserSessionPublishPlan(valid diamond) = %v", err)
	}
}

func TestValidateUserSessionPublishPlanRejectsInvalid(t *testing.T) {
	tooMany := make([]UserSessionPublishPlanTask, UserSessionPublishMaxChildren+1)
	for i := range tooMany {
		tooMany[i] = UserSessionPublishPlanTask{ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("Task %d", i), Body: "Body"}
	}
	cases := map[string][]UserSessionPublishPlanTask{
		"too many tasks": tooMany,
		"missing id":     {{Title: "Task 1", Body: "Body"}},
		"whitespace id":  {{ID: "t 1", Title: "Task 1", Body: "Body"}},
		"duplicate id": {
			{ID: "t1", Title: "Task 1", Body: "A"},
			{ID: "t1", Title: "Task 2", Body: "B"},
		},
		"missing title": {{ID: "t1", Title: "   ", Body: "A"}},
		"title too long": {
			{ID: "t1", Title: strings.Repeat("a", UserSessionPublishMaxTitleRunes+1), Body: "A"},
		},
		"body too large": {
			{ID: "t1", Title: "Task 1", Body: strings.Repeat("b", UserSessionPublishMaxBodyBytes+1)},
		},
		"dangling dependency": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"missing"}},
		},
		"self cycle": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"t1"}},
		},
		"two-node cycle": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"t2"}},
			{ID: "t2", Title: "Task 2", Body: "B", DependsOn: []string{"t1"}},
		},
		"three-node cycle": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"t3"}},
			{ID: "t2", Title: "Task 2", Body: "B", DependsOn: []string{"t1"}},
			{ID: "t3", Title: "Task 3", Body: "C", DependsOn: []string{"t2"}},
		},
	}
	for name, plan := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateUserSessionPublishPlan(plan); err == nil {
				t.Errorf("ValidateUserSessionPublishPlan(%s) = nil, want error", name)
			}
		})
	}
}
