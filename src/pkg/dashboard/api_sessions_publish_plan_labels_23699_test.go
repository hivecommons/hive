package dashboard

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A plan RFC records the labels it was filed with (the repository's
// spelling, only labels the repository has) in a spek:labels block, which
// the release reads to label the tasks it files later; a publish without
// labels writes no block (hivecommons/hive#23699).
func TestSessionPublishPlanRecordsItsLabelsForTheRelease(t *testing.T) {
	const umbrella = `<!-- spek:publish name=labels artifact_id=spk_labels target=github -->`
	task := map[string]any{"id": "t1", "title": "Add schema", "body": "Define types."}

	e, gh := newPublishTestEnv(t, publishOn())
	gh.repoLabels = []string{"V6"}
	id := e.create(t, callerRW, "spec")
	body := publishPlanBody(umbrella, task)
	body["labels"] = []string{"v6", "release/next"}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusCreated {
		t.Fatalf("plan publish with labels = %d %s, want 201", rec.Code, rec.Body.String())
	}
	got, found, err := spekmarker.ParseLabels(gh.creates[0].Body)
	if !found || err != nil || !reflect.DeepEqual(got, []string{"V6"}) {
		t.Fatalf("RFC labels block = %v found:%v err:%v, want [V6]", got, found, err)
	}
	if plan, ok, err := spekmarker.ParsePlan(gh.creates[0].Body); !ok || err != nil || len(plan) != 1 {
		t.Fatalf("the labels block broke the plan block: %v %v %v", plan, ok, err)
	}

	e2, gh2 := newPublishTestEnv(t, publishOn())
	id2 := e2.create(t, callerRW, "spec")
	if rec := e2.publishReq(t, callerRW, id2, publishPlanBody(umbrella, task), nil); rec.Code != http.StatusCreated {
		t.Fatalf("plan publish without labels = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if _, found, _ := spekmarker.ParseLabels(gh2.creates[0].Body); found {
		t.Errorf("a publish without labels wrote a labels block: %q", gh2.creates[0].Body)
	}
}
