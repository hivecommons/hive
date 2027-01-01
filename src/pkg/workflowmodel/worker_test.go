package workflowmodel

import (
	"testing"
	"time"
)

// The worker lane's mode and clocks (hivecommons/hive#28663): spec.worker
// compiles, refuses what it cannot read, and a workflow that declares none
// keeps the hive's settings.

func TestCompileWorkerValid(t *testing.T) {
	parked := true
	limit := 2
	ws := WorkerSpec{
		Mode:               "simple",
		SimpleParkedFix:    &parked,
		PRWaitOwnDraftIdle: "45m",
		PRWaitOfferLimit:   "20m",
		PRWaitRecheck:      "2h",
		PRCopyAfter:        "off",
		PRStuckAfter:       "90m",
		PRRetryPauseMax:    "12h",
		PRTakeoverLimit:    &limit,
	}
	w, errs := CompileWorker(ws)
	if len(errs) != 0 {
		t.Fatalf("errs %v", errs)
	}
	if w == nil || w.SimpleMode == nil || !*w.SimpleMode {
		t.Fatalf("mode %+v", w)
	}
	if w.SimpleParkedFix == nil || !*w.SimpleParkedFix {
		t.Fatalf("parked fix %+v", w)
	}
	if w.PRWaitOwnDraftIdle == nil || !w.PRWaitOwnDraftIdle.On || w.PRWaitOwnDraftIdle.Wait != 45*time.Minute {
		t.Fatalf("own draft idle %+v", w.PRWaitOwnDraftIdle)
	}
	if w.PRCopyAfter == nil || w.PRCopyAfter.On {
		t.Fatalf("copy after must be off: %+v", w.PRCopyAfter)
	}
	if w.PRStuckAfter == nil || w.PRStuckAfter.Wait != 90*time.Minute {
		t.Fatalf("stuck after %+v", w.PRStuckAfter)
	}
	if w.PRWaitOfferLimit == nil || *w.PRWaitOfferLimit != 20*time.Minute {
		t.Fatalf("offer limit %+v", w.PRWaitOfferLimit)
	}
	if w.PRWaitRecheck == nil || *w.PRWaitRecheck != 2*time.Hour {
		t.Fatalf("recheck %+v", w.PRWaitRecheck)
	}
	if w.PRRetryPauseMax == nil || *w.PRRetryPauseMax != 12*time.Hour {
		t.Fatalf("retry pause max %+v", w.PRRetryPauseMax)
	}
	if w.PRTakeoverLimit == nil || *w.PRTakeoverLimit != 2 {
		t.Fatalf("takeover limit %+v", w.PRTakeoverLimit)
	}
}

func TestCompileWorkerInvalid(t *testing.T) {
	for _, ws := range []*WorkerSpec{
		{Mode: "sometimes"},
		{PRWaitOwnDraftIdle: "soon"},
		{PRWaitOwnDraftIdle: "-5m"},
		{PRWaitOfferLimit: "later"},
		{PRCopyAfter: "whenever"},
		{PRStuckAfter: "-1h"},
		{PRWaitRecheck: "no"},
		{PRRetryPauseMax: "maybe"},
	} {
		if _, errs := CompileWorker(ws); len(errs) == 0 {
			t.Fatalf("%+v compiled", ws)
		}
	}
}

func TestCompileWorkerZeroSpec(t *testing.T) {
	// A zero section declares nothing: every field keeps the hive's
	// setting, and the model's hash does not change.
	for i := 0; i < 2; i++ {
		w, errs := CompileWorker(WorkerSpec{})
		if w != nil || errs != nil {
			t.Fatalf("%+v %v", w, errs)
		}
	}
}

// A model that declares none of the section keeps its hash, so
// hive-default's golden file does not change.
func TestWorkerSpecKeepsExistingHash(t *testing.T) {
	base := techdocs(t)
	before := base.Hash()
	p, _, err := Compile(base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Worker != nil {
		t.Fatal("techdocs declares no worker section")
	}
	again := techdocs(t)
	again.Spec.Worker = WorkerSpec{}
	if again.Hash() != before {
		t.Fatal("an empty worker section must not change the hash")
	}
	again.Spec.Worker = WorkerSpec{Mode: "simple"}
	if again.Hash() == before {
		t.Fatal("a declared mode must change the hash")
	}
}

func TestCompileWorkerDiagnostics(t *testing.T) {
	m := techdocs(t)
	m.Spec.Worker = WorkerSpec{Mode: "sometimes", PRWaitOfferLimit: "later"}
	_, diags, err := Compile(m)
	if err == nil {
		t.Fatal("must refuse")
	}
	var codes []string
	for _, d := range diags {
		codes = append(codes, d.Code)
	}
	if !contains(codes, CodeBadWorker) {
		t.Fatalf("diagnostics %v", codes)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestProfileEffectiveWorkerMode(t *testing.T) {
	m := techdocs(t)
	p, _, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.EffectiveWorkerMode("detailed"); got != "detailed" {
		t.Fatalf("no declaration must keep the hive's mode, got %q", got)
	}
	if p.SimpleWorkflow(true) != true || p.SimpleWorkflow(false) != false {
		t.Fatal("no declaration must keep the hive's answer")
	}
	m = techdocs(t)
	m.Spec.Worker = WorkerSpec{Mode: "simple"}
	p, _, err = Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.EffectiveWorkerMode("detailed"); got != WorkerModeSimple {
		t.Fatalf("got %q", got)
	}
	if !p.SimpleWorkflow(false) {
		t.Fatal("a simple workflow is simple whatever the hive says")
	}
	m = techdocs(t)
	m.Spec.Worker = WorkerSpec{Mode: "detailed"}
	p, _, err = Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	if p.SimpleWorkflow(true) {
		t.Fatal("a detailed workflow is detailed whatever the hive says")
	}
	if p.EffectiveWorkerMode("simple") != WorkerModeDetailed {
		t.Fatal("detailed must win")
	}
}
