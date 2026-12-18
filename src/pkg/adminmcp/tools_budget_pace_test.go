package adminmcp

import "testing"

// budget_pace_read is a listed, argument-free, read-only tool answered by
// GET /api/governor/budget-pace (#24945).
func TestBudgetPaceReadToolReadsBudgetPace(t *testing.T) {
	if !AllowedTool(ToolBudgetPaceRead) {
		t.Fatal("budget_pace_read is not an allowed tool")
	}
	if path, ok := ReadPath(ToolBudgetPaceRead, 0); !ok || path != "/api/governor/budget-pace" {
		t.Fatalf("budget_pace_read path = %q, %v", path, ok)
	}
	var found bool
	for _, tool := range Tools() {
		if tool["name"] != ToolBudgetPaceRead {
			continue
		}
		found = true
		annotations, _ := tool["annotations"].(map[string]any)
		if annotations["readOnlyHint"] != true {
			t.Fatalf("annotations = %#v", annotations)
		}
		schema, _ := tool["inputSchema"].(map[string]any)
		if props, _ := schema["properties"].(map[string]any); len(props) != 0 {
			t.Fatalf("budget_pace_read takes no arguments, schema properties = %#v", props)
		}
	}
	if !found {
		t.Fatal("budget_pace_read tool not listed")
	}
}
