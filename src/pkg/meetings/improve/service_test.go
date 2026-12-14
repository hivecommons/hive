package improve

import (
	"context"
	"errors"
	"testing"
	"time"
)

var errFile = errors.New("file failed")

func newTestService(t *testing.T, now *time.Time) (*Service, *fakeFiler) {
	t.Helper()
	st := newTestStore(now)
	f := newFakeFiler()
	p := NewPass(Options{Store: st, Filer: f, Repo: "o/r", MinEvidence: 1, MaxPerPass: 2, MaxPerDay: 10,
		Window: 24 * time.Hour, Backoff: 24 * time.Hour, Now: func() time.Time { return *now }})
	return NewService(st, p, 24*time.Hour, nil), f
}

func TestServiceRunPassAndView(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc, f := newTestService(t, &now)
	addSignals(svc.store, now.Add(-time.Hour), "how do I deploy the operator", 2)
	if svc.Interval() != 24*time.Hour {
		t.Fatalf("interval %v", svc.Interval())
	}
	svc.RunPass(context.Background())
	v := svc.View()
	if !v.Enabled || v.SignalCount != 2 || len(v.Filed) != 1 || v.LastRun.IsZero() {
		t.Fatalf("view after pass: %+v", v)
	}
	if v.Config.Repo != "o/r" || v.Config.MaxPerPass != 2 {
		t.Fatalf("view config: %+v", v.Config)
	}
	if len(v.OpenCandidates) != 0 {
		t.Fatalf("the filed theme is backed off, open candidates: %+v", v.OpenCandidates)
	}
	out, err := svc.MeetingsImproveView()
	if err != nil || out == nil {
		t.Fatalf("dashboard view: %v %v", out, err)
	}
	if len(f.refs) != 1 {
		t.Fatalf("filed refs: %+v", f.refs)
	}
}

func TestServiceViewShowsOpenCandidate(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc, _ := newTestService(t, &now)
	addSignals(svc.store, now.Add(-time.Hour), "where is the release schedule", 2)
	v := svc.View()
	if len(v.OpenCandidates) != 1 || !v.LastRun.IsZero() {
		t.Fatalf("open candidate view (no pass yet, so LastRun is zero): %+v", v)
	}
	if !v.GeneratedAt.Equal(now) {
		t.Fatalf("generated at %v, want %v", v.GeneratedAt, now)
	}
	now = now.Add(24 * time.Hour)
	v = svc.View()
	if len(v.OpenCandidates) != 0 || !v.GeneratedAt.Equal(now) {
		t.Fatalf("expired candidate view: %+v", v)
	}
}

func TestServiceRecordsErrorsAndMeasurements(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc, f := newTestService(t, &now)
	addSignals(svc.store, now.Add(-2*time.Hour), "how do I deploy the operator", 3)
	svc.RunPass(context.Background())
	now = now.Add(2 * time.Hour)
	addSignals(svc.store, now.Add(-time.Hour), "how do I deploy the operator", 1)
	f.state[f.refs[0]] = StateClosed
	svc.RunPass(context.Background())
	v := svc.View()
	if len(v.Measurements) != 1 || v.Filed[0].Status != StateClosed {
		t.Fatalf("measurement view: %+v", v)
	}
}

func TestServiceLastError(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc, f := newTestService(t, &now)
	f.err = errFile
	addSignals(svc.store, now.Add(-time.Hour), "how do I deploy the operator", 2)
	svc.RunPass(context.Background())
	if v := svc.View(); v.LastError == "" {
		t.Fatalf("a filing error should surface in the view: %+v", v)
	}
}
