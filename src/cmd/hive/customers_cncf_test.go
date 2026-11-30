package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/customers"
)

// restoreCNCFProject puts the process-wide detection result back after a
// test that publishes one.
func restoreCNCFProject(t *testing.T) {
	t.Helper()
	prev := config.CustomersCNCFProject()
	config.SetCustomersCNCFProject(config.CustomersCNCFProjectStatus{})
	t.Cleanup(func() { config.SetCustomersCNCFProject(prev) })
}

// devstatsRepoIndex is a small slice of the devstats Repos answer.
func devstatsRepoIndex() map[string]string {
	return map[string]string{
		"argoproj/argo-cd":        "Argo",
		"argoproj/argo-workflows": "Argo",
		"cilium/cilium":           "Cilium",
		"cncf/toc":                "CNCF TOC",
		"cncf/landscape":          "CNCF",
		"someone/unassigned":      "Not specified",
		"mixed/a":                 "Argo",
		"mixed/b":                 "Cilium",
	}
}

func TestParseDevstatsRepos(t *testing.T) {
	m, err := parseDevstatsRepos(devstatsReposResponse{Repos: []string{"ArgoProj/Argo-CD", "cilium/cilium"}, RepoGroups: []string{"Argo", "Cilium"}})
	if err != nil || m["argoproj/argo-cd"] != "Argo" || m["cilium/cilium"] != "Cilium" {
		t.Fatalf("index = %v, %v", m, err)
	}
	for _, bad := range []devstatsReposResponse{
		{},
		{Error: "boom"},
		{Repos: []string{"a/b"}, RepoGroups: []string{}},
	} {
		if _, err := parseDevstatsRepos(bad); !errors.Is(err, errDevstatsRepos) {
			t.Errorf("%+v: err = %v, want errDevstatsRepos", bad, err)
		}
	}
}

func TestMatchCNCFProject(t *testing.T) {
	repos := devstatsRepoIndex()
	for _, tc := range []struct {
		managed       []string
		project, repo string
	}{
		{[]string{"acme/app", "ArgoProj/Argo-CD"}, "Argo", "ArgoProj/Argo-CD"},
		{[]string{"acme/app"}, "", ""},
		{nil, "", ""},
		// Foundation repos and unassigned repos are not a CNCF project.
		{[]string{"cncf/toc", "cncf/landscape", "someone/unassigned"}, "", ""},
		// A repo devstats has not listed yet matches through its owner.
		{[]string{"argoproj/brand-new"}, "Argo", "argoproj/brand-new"},
		// An owner spread over several projects is not enough.
		{[]string{"mixed/c"}, "", ""},
		// An exact match wins over an earlier owner-only match.
		{[]string{"argoproj/brand-new", "cilium/cilium"}, "Cilium", "cilium/cilium"},
	} {
		p, r := matchCNCFProject(tc.managed, repos)
		if p != tc.project || r != tc.repo {
			t.Errorf("%v = %q %q, want %q %q", tc.managed, p, r, tc.project, tc.repo)
		}
	}
}

// cncfConfig is a config whose devstats switch is unset, managing repos.
func cncfConfig(repos ...string) *config.Config {
	cfg := &config.Config{}
	cfg.Project.Repos = repos
	return cfg
}

func TestCNCFDetectorDetectsCachesAndFailsClosed(t *testing.T) {
	clearEnrichmentEnvCmd(t)
	t.Setenv(config.EnvCustomersEnrichmentDevstatsEnabled, "")
	restoreCNCFProject(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	fetches := 0
	var fetchErr error
	d := &cncfDetector{fetch: func(context.Context) (map[string]string, error) {
		fetches++
		if fetchErr != nil {
			return nil, fetchErr
		}
		return devstatsRepoIndex(), nil
	}}
	cfg := cncfConfig("argoproj/argo-cd")
	ctx := context.Background()

	d.detect(ctx, cfg, now, nil)
	if st := config.CustomersCNCFProject(); !st.Detected() || st.Project != "Argo" || st.Repo != "argoproj/argo-cd" {
		t.Fatalf("status = %+v, want Argo detected", st)
	}
	if !cfg.CustomersEnrichmentDevstatsEnabled() || !cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("a CNCF-project hive with Customers on must default gitdm and devstats on")
	}
	// Cached inside the refresh interval.
	d.detect(ctx, cfg, now.Add(time.Hour), nil)
	if fetches != 1 {
		t.Fatalf("fetches = %d, want 1 (cached)", fetches)
	}
	// A short outage keeps the recent answer for the same repos.
	fetchErr = errors.New("devstats down")
	d.detect(ctx, cfg, now.Add(customersCNCFRefresh), nil)
	if fetches != 2 || !config.CustomersCNCFProject().Detected() {
		t.Fatalf("short outage: fetches %d, status %+v", fetches, config.CustomersCNCFProject())
	}
	// A long outage fails closed.
	d.detect(ctx, cfg, now.Add(customersCNCFMaxStale+time.Hour), nil)
	if st := config.CustomersCNCFProject(); st.State != config.CNCFProjectUnavailable || cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatalf("long outage: status %+v, devstats on %v; want unavailable and off", st, cfg.CustomersEnrichmentDevstatsEnabled())
	}
	if !cfg.CustomersEnrichmentGitdmEnabled() {
		t.Fatal("a detection failure must not touch gitdm")
	}
	// Changing the managed repos re-detects at once.
	fetchErr = nil
	other := cncfConfig("acme/app")
	d.detect(ctx, other, now.Add(customersCNCFMaxStale+2*time.Hour), nil)
	if st := config.CustomersCNCFProject(); st.State != config.CNCFProjectNone || other.CustomersEnrichmentDevstatsEnabled() {
		t.Fatalf("non-CNCF repos: %+v", st)
	}
}

// A first detection that fails leaves devstats off.
func TestCNCFDetectorFirstFailureIsOff(t *testing.T) {
	clearEnrichmentEnvCmd(t)
	t.Setenv(config.EnvCustomersEnrichmentDevstatsEnabled, "")
	restoreCNCFProject(t)
	d := &cncfDetector{fetch: func(context.Context) (map[string]string, error) { return nil, errors.New("offline") }}
	cfg := cncfConfig("argoproj/argo-cd")
	d.detect(context.Background(), cfg, time.Now(), nil)
	if st := config.CustomersCNCFProject(); st.State != config.CNCFProjectUnavailable || cfg.CustomersEnrichmentDevstatsEnabled() {
		t.Fatalf("status %+v; devstats must stay off", st)
	}
}

// Detection only runs while the default decides: not with devstats set
// explicitly, not with enrichment or Customers off.
func TestCNCFDetectorSkipsWhenDefaultDoesNotApply(t *testing.T) {
	clearEnrichmentEnvCmd(t)
	t.Setenv(config.EnvCustomersEnrichmentDevstatsEnabled, "")
	restoreCNCFProject(t)
	fetches := 0
	d := &cncfDetector{fetch: func(context.Context) (map[string]string, error) { fetches++; return devstatsRepoIndex(), nil }}
	off := false
	explicit := cncfConfig("argoproj/argo-cd")
	explicit.Customers.Enrichment.Devstats.Enabled = &off
	noEnrichment := cncfConfig("argoproj/argo-cd")
	noEnrichment.Customers.Enrichment.Enabled = &off
	noCustomers := cncfConfig("argoproj/argo-cd")
	noCustomers.Customers.Enabled = &off
	for _, cfg := range []*config.Config{explicit, noEnrichment, noCustomers} {
		d.detect(context.Background(), cfg, time.Now(), nil)
	}
	if fetches != 0 {
		t.Fatalf("fetches = %d, want 0", fetches)
	}
	if explicit.CustomersEnrichmentDevstatsEnabled() || noEnrichment.CustomersEnrichmentDevstatsEnabled() || noCustomers.CustomersEnrichmentDevstatsEnabled() {
		t.Fatal("devstats must be off in every case")
	}
}

// The sweep looks people up on devstats by default on a CNCF-project hive,
// and not when detection fails.
func TestCustomersEnrichmentDevstatsDefaultInPass(t *testing.T) {
	restoreCNCFProject(t)
	h, ds := devstatsHarness(t, 0)
	h.cfg.Customers.Enrichment.Devstats.Enabled = nil
	h.cfg.Project.Repos = []string{"argoproj/argo-cd"}
	failing := true
	h.enr.cncf = &cncfDetector{fetch: func(context.Context) (map[string]string, error) {
		if failing {
			return nil, errors.New("offline")
		}
		return devstatsRepoIndex(), nil
	}}
	if _, err := h.svc.svc.Add(ownerViewer, "Ada", []customers.Identity{{Kind: customers.KindGitHub, Value: "ada"}}); err != nil {
		t.Fatal(err)
	}
	if res := h.pass(); res.Devstats != 0 || len(ds.queries) != 0 {
		t.Fatalf("failed detection pass = %+v, queries %v; want no devstats lookups", res, ds.queries)
	}
	failing = false
	h.now = h.now.Add(customersCNCFRetry)
	if res := h.pass(); res.Devstats != 1 || len(ds.queries) != 1 || ds.queries[0].GitHubLogin != "ada" {
		t.Fatalf("CNCF-project pass = %+v, queries %v; want one login lookup", res, ds.queries)
	}
}
