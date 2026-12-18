package github

import (
	"strings"
	"sync"
	"testing"
)

// captureStackAudits records every stack recognition row c delivers.
func captureStackAudits(c *Client) *[]AuditRecord {
	var rows []AuditRecord
	c.SetAttributionHooks(AttributionHooks{AuditRecord: func(r AuditRecord) {
		if r.Action == AuditActionConsolidatorStackCarried || r.Action == AuditActionConsolidatorStackReleased {
			rows = append(rows, r)
		}
	}})
	return &rows
}

// hivecommons/hive#25157: stack recognition writes one row when a PR is
// first seen carried and one when it stops being carried, and nothing on an
// enumeration that changes nothing.
func TestStackRecognition_AuditedOncePerTransition(t *testing.T) {
	c := &Client{}
	rows := captureStackAudits(c)

	c.rememberStackConsolidations("o/r", map[int]int{11: 20}, map[int]string{11: CarriedViaContainment})
	if len(*rows) != 1 {
		t.Fatalf("first recognition wrote %d rows, want 1", len(*rows))
	}
	got := (*rows)[0]
	if got.Action != AuditActionConsolidatorStackCarried || got.Target != 11 || got.Repo != "o/r" {
		t.Fatalf("carried row = %+v, want consolidator_stack_carried on o/r#11", got)
	}
	for _, want := range []string{"carrier=20", "via=" + CarriedViaContainment, "event_key=stack-carried:o/r#11@20"} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("carried row detail lacks %q: %s", want, got.Detail)
		}
	}

	// The same recognition again is not an event.
	c.rememberStackConsolidations("o/r", map[int]int{11: 20}, map[int]string{11: CarriedViaContainment})
	if len(*rows) != 1 {
		t.Fatalf("unchanged recognition wrote %d rows total, want still 1", len(*rows))
	}

	// The stack stops carrying #11: one release row.
	c.rememberStackConsolidations("o/r", nil, nil)
	if len(*rows) != 2 {
		t.Fatalf("release wrote %d rows total, want 2", len(*rows))
	}
	rel := (*rows)[1]
	if rel.Action != AuditActionConsolidatorStackReleased || rel.Target != 11 ||
		!strings.Contains(rel.Detail, "event_key=stack-released:o/r#11@20") {
		t.Fatalf("release row = %+v, want consolidator_stack_released for o/r#11 from #20", rel)
	}
	if _, ok := c.StackCarriedIn("o/r", 11); ok {
		t.Fatal("o/r#11 still reported carried after release")
	}

	// Nothing carried before or after: no row.
	c.rememberStackConsolidations("o/r", nil, nil)
	if len(*rows) != 2 {
		t.Fatalf("empty enumeration wrote %d rows total, want 2", len(*rows))
	}
}

// A body-line carry (no Via) names its signal as body-line, and a carry
// moving to a different stack PR is a release from the old one plus a carry
// by the new one.
func TestStackRecognition_CarrierChangeAuditsBothSides(t *testing.T) {
	c := &Client{}
	rows := captureStackAudits(c)
	c.rememberStackConsolidations("o/r", map[int]int{5: 7}, nil)
	c.rememberStackConsolidations("o/r", map[int]int{5: 9}, nil)
	if len(*rows) != 3 {
		t.Fatalf("got %d rows, want carried, carried, released: %+v", len(*rows), *rows)
	}
	if !strings.Contains((*rows)[0].Detail, "via=body-line") {
		t.Errorf("body-line carry detail = %s, want via=body-line", (*rows)[0].Detail)
	}
	if (*rows)[1].Action != AuditActionConsolidatorStackCarried || !strings.Contains((*rows)[1].Detail, "carrier=9") {
		t.Errorf("second row = %+v, want carried by #9", (*rows)[1])
	}
	if (*rows)[2].Action != AuditActionConsolidatorStackReleased || !strings.Contains((*rows)[2].Detail, "carrier=7") {
		t.Errorf("third row = %+v, want released from #7", (*rows)[2])
	}
}

// hivecommons/hive#25181 review: concurrent enumerations of one repository
// must emit rows in the order the index was committed, so the trail for a
// PR alternates carried/released and ends in the index's final state.
func TestStackRecognition_ConcurrentRowsFollowCommitOrder(t *testing.T) {
	c := &Client{}
	var mu sync.Mutex
	var actions []string
	c.SetAttributionHooks(AttributionHooks{AuditRecord: func(r AuditRecord) {
		if r.Action == AuditActionConsolidatorStackCarried || r.Action == AuditActionConsolidatorStackReleased {
			mu.Lock()
			actions = append(actions, r.Action)
			mu.Unlock()
		}
	}})
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				c.rememberStackConsolidations("o/r", map[int]int{11: 20}, nil)
			} else {
				c.rememberStackConsolidations("o/r", nil, nil)
			}
		}(i)
	}
	wg.Wait()
	want := AuditActionConsolidatorStackCarried
	for i, got := range actions {
		if got != want {
			t.Fatalf("row %d = %s, want %s (rows out of commit order): %v", i, got, want, actions)
		}
		if want == AuditActionConsolidatorStackCarried {
			want = AuditActionConsolidatorStackReleased
		} else {
			want = AuditActionConsolidatorStackCarried
		}
	}
	_, carried := c.StackCarriedIn("o/r", 11)
	lastCarried := len(actions) > 0 && actions[len(actions)-1] == AuditActionConsolidatorStackCarried
	if carried != lastCarried {
		t.Fatalf("index carried=%v but the last row says carried=%v", carried, lastCarried)
	}
}
