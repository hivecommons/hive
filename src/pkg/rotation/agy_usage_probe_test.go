package rotation

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// agyUsageOK is a usage answer with one Gemini bucket that has 55% left.
const agyUsageOK = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.55,"reset_time":"2026-09-20T00:00:00Z"}]}]}}}`

// agyStandIn puts a shell script named agy first on PATH.
func agyStandIn(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// agy prints notices on stderr beside its answer. Only stdout is the answer.
func TestAgyProbeReadsStdoutOnly(t *testing.T) {
	agyStandIn(t, "echo 'a new version is available' >&2\ncat <<'EOF'\n"+agyUsageOK+"\nEOF\n")
	h := AgyProber{ThresholdPct: 80}.Probe(context.Background())
	if h.ProbeErr != nil || h.PctRemaining != 55 {
		t.Fatalf("PctRemaining = %d, cause = %q, err = %v; want 55 and no error", h.PctRemaining, h.ProbeErrCause, h.ProbeErr)
	}
}

// A signed-out agy asks for a sign-in on stderr and then waits a minute for it.
func TestAgyProbeSignedOutIsNoCredentials(t *testing.T) {
	agyStandIn(t, "echo 'Authentication required. Please visit the URL to log in:' >&2\nexec sleep 20\n")
	start := time.Now()
	h := AgyProber{ThresholdPct: 80}.Probe(context.Background())
	if h.ProbeErrCause != ProbeCauseNoCredentials || !h.Available {
		t.Fatalf("cause = %q, available = %t, err = %v; want %q and available", h.ProbeErrCause, h.Available, h.ProbeErr, ProbeCauseNoCredentials)
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("the probe took %s; want it to stop agy as soon as agy asks for a sign-in", took)
	}
}

func TestAgyProbeOutOfTimeIsTimeout(t *testing.T) {
	agyStandIn(t, "exec sleep 20\n")
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	h := AgyProber{ThresholdPct: 80}.Probe(ctx)
	if h.ProbeErrCause != ProbeCauseTimeout || !h.Available {
		t.Fatalf("cause = %q, available = %t, err = %v; want %q and available", h.ProbeErrCause, h.Available, h.ProbeErr, ProbeCauseTimeout)
	}
}

// A first call after a start can take longer than the 10 s other CLIs get.
func TestAgyProbeAllowsASlowAnswer(t *testing.T) {
	agyStandIn(t, "sleep 11\ncat <<'EOF'\n"+agyUsageOK+"\nEOF\n")
	h := AgyProber{ThresholdPct: 80}.Probe(context.Background())
	if h.ProbeErr != nil || h.PctRemaining != 55 {
		t.Fatalf("PctRemaining = %d, cause = %q, err = %v; want 55 and no error", h.PctRemaining, h.ProbeErrCause, h.ProbeErr)
	}
}

// signedOutSource reports a signed-out agy until signedInAfter has passed
// (0: forever), and records when it was asked.
type signedOutSource struct {
	start         time.Time
	signedInAfter time.Duration
	asked         []time.Duration
}

func (s *signedOutSource) Provider() string { return "google" }

func (s *signedOutSource) Probe(context.Context) Headroom {
	at := time.Since(s.start)
	s.asked = append(s.asked, at)
	if s.signedInAfter > 0 && at >= s.signedInAfter {
		return Headroom{Provider: "google", Available: true, PctRemaining: 55}
	}
	return failOpen("google", withCause(ProbeCauseNoCredentials, fmt.Errorf("signed out")))
}

// The standalone publisher looks again soon after a signed-out agy reading, so
// a new sign-in does not wait for the five-minute poll. It stops doing so once
// signed in, after an hour, and where agy would open a browser each time.
func TestAgyPublisherRetriesSoonWhileSignedOut(t *testing.T) {
	// The first ten minutes at one look per five minutes and one per 30 s.
	slow := []time.Duration{0, 5 * time.Minute}
	quick := []time.Duration{0, 30 * time.Second, time.Minute, 90 * time.Second, 5 * time.Minute}
	for _, tc := range []struct {
		name          string
		backend       string
		opener        bool
		signedInAfter time.Duration
		want          []time.Duration
	}{
		{"agy signs in after 80 s", "agy", false, 80 * time.Second, quick},
		{"agy with a browser opener on PATH", "agy", true, 80 * time.Second, slow},
		{"the gemini backend", "gemini", false, 80 * time.Second, slow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agyPublisherPath(t, tc.opener)
			asked := agyPublisherAsked(t, tc.backend, tc.signedInAfter, 9*time.Minute)
			if fmt.Sprint(asked) != fmt.Sprint(tc.want) {
				t.Errorf("agy was asked at %v, want %v", asked, tc.want)
			}
		})
	}
	t.Run("agy never signs in", func(t *testing.T) {
		agyPublisherPath(t, false)
		asked := agyPublisherAsked(t, "agy", 0, 3*time.Hour+time.Minute)
		firstHour, later := 0, 0
		for _, at := range asked {
			if at < time.Hour {
				firstHour++
			} else if at > time.Hour+time.Minute {
				later++
			}
		}
		// 24 five-minute polls lie between 1 h 1 min and 3 h 1 min.
		if firstHour < 110 || firstHour > 135 || later != 24 {
			t.Errorf("agy was asked %d times in the first hour and %d times in the two hours after; want about 120, then 24", firstHour, later)
		}
	})
}

// agyPublisherPath makes PATH one directory, with or without xdg-open in it.
func agyPublisherPath(t *testing.T, opener bool) {
	t.Helper()
	dir := t.TempDir()
	if opener {
		if err := os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// agyPublisherAsked runs the standalone publisher for `run` on a fake clock and
// returns when it asked for a reading.
func agyPublisherAsked(t *testing.T, backend string, signedInAfter, run time.Duration) []time.Duration {
	t.Helper()
	dir := t.TempDir()
	var asked []time.Duration
	synctest.Test(t, func(t *testing.T) {
		m, ok := NewContributorBackendReadingPublisher(dir, "", backend)
		if !ok {
			t.Fatalf("no publisher for %q", backend)
		}
		source := &signedOutSource{start: time.Now(), signedInAfter: signedInAfter}
		m.probers = []HeadroomSource{source}
		ctx, cancel := context.WithCancel(context.Background())
		done := m.StartPublishing(ctx)
		time.Sleep(run)
		synctest.Wait()
		cancel()
		<-done
		asked = source.asked
	})
	return asked
}
