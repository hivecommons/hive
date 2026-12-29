package main

import (
	"os"
	"strings"
	"testing"
)

func TestEvalCyclePublishesStatusBeforeDispatchingKicks(t *testing.T) {
	src, err := os.ReadFile("main_eval_cycle.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	publish := strings.Index(body, "statusPublished := dashSrv.UpdateStatusIfFresh(statusPayload, buildEpoch)")
	if publish < 0 {
		t.Fatal("final status publish block not found")
	}
	dispatch := strings.Index(body, "dispatchAgentKicks(messages, releaseProviderBudgetProbe")
	if dispatch < 0 {
		t.Fatal("kick dispatch block not found")
	}
	if n := strings.Count(body, "dispatchAgentKicks(messages, releaseProviderBudgetProbe"); n != 1 {
		t.Fatalf("want exactly one kick dispatch per eval cycle, found %d", n)
	}
	if dispatch < publish {
		t.Fatalf("kick dispatch occurs before final status publish; /api/status and S8 can be starved by blocking SendKick")
	}
	// The digest reads GitHub once per finding: neither the board nor a due
	// kick waits for it (hivecommons/hive#27873).
	digest := strings.Index(body, "\n\tadvisoryDigestPass()\n")
	if digest < 0 {
		t.Fatal("advisory digest pass not found")
	}
	if digest < dispatch {
		t.Fatal("the advisory digest is built before the kicks are dispatched")
	}
}
