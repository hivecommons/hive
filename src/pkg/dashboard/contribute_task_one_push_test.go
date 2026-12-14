package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/worksource"
)

// Both the direct-push and the fork prompts ask for one push per turn
// (push coalescing, hivecommons/hive#22652).
func TestTaskPromptAsksForOnePushPerTurn(t *testing.T) {
	for _, canPush := range []bool{true, false} {
		prompt := buildTaskPromptForContributor(
			worksource.Ref{Repo: "alice/widgets", Number: 42}, "fix checkout", canPush, "")
		if !strings.Contains(prompt, taskPromptOnePushPerTurn) {
			t.Errorf("canPush=%v: prompt does not ask for one push per turn:\n%s", canPush, prompt)
		}
	}
}
