package main

import (
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestForgejoQueueAdmissionWiring: forgejo.integration.queue_audience turns
// the queue-admission pass on, its verdict gate reads the hive's recorded
// review aggregate head-pinned, and the queue identity's client is built with
// a hive:queue JWT for that audience — a second, non-author identity
// (hivecommons/hive#25939). Without the audience the sweeper is unchanged.
func TestForgejoQueueAdmissionWiring(t *testing.T) {
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(t.TempDir(), "verdicts", review.ReviewVerdictsFile)
	t.Cleanup(func() { review.ReviewVerdictsPath = orig })
	artifact := review.Artifact{Items: []review.Aggregate{
		{Repo: "acme/widgets", Number: 7, HeadSHA: "abc", Verdict: review.VerdictApprove, MergeEligible: true},
		{Repo: "acme/widgets", Number: 8, HeadSHA: "def", Verdict: review.VerdictChangesRequested},
	}}
	if err := review.WriteArtifact(review.ReviewVerdictsPath, artifact); err != nil {
		t.Fatal(err)
	}

	cfg := forgejoSweepTestConfig()
	s := forgejoSweeperFor(cfg, forgejoSweepDeps{})
	if s.AdmitClient != nil || s.ApprovedVerdict != nil || s.DCOLabel != "" {
		t.Fatalf("without queue_audience: AdmitClient set=%t ApprovedVerdict set=%t DCOLabel=%q, want the pass off", s.AdmitClient != nil, s.ApprovedVerdict != nil, s.DCOLabel)
	}

	keyFile := filepath.Join(t.TempDir(), "forgejo-jwt.pem")
	writeForgejoRESTTestKey(t, keyFile)
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer:        "https://keys.example.com",
		KeyFile:       keyFile,
		Audiences:     map[string]string{"contributor": "aud-c"},
		QueueAudience: "aud-queue",
	}
	s = forgejoSweeperFor(cfg, forgejoSweepDeps{})
	if s.AdmitClient == nil || s.ApprovedVerdict == nil {
		t.Fatal("with queue_audience: want the admission pass wired")
	}
	if s.DCOLabel != stagelabels.DCOLabel {
		t.Errorf("DCOLabel = %q, want %q", s.DCOLabel, stagelabels.DCOLabel)
	}
	if !s.ApprovedVerdict("acme/widgets", 7, "abc") {
		t.Error("the recorded approval for acme/widgets#7@abc must admit")
	}
	if s.ApprovedVerdict("acme/widgets", 7, "moved") {
		t.Error("a head the aggregate never approved must not admit")
	}
	if s.ApprovedVerdict("acme/widgets", 8, "def") {
		t.Error("a recorded change request must not admit")
	}

	// The queue identity's client is built with a hive:queue JWT for the
	// configured audience, never the sweep's access token.
	t.Setenv(testForgejoTokenEnv, "fj-secret")
	var gotToken string
	prev := newForgejoSweepAPI
	newForgejoSweepAPI = func(token string, opts forge.Options) (forge.SweepAPI, error) {
		gotToken = token
		return &sweepAPIStub{}, nil
	}
	t.Cleanup(func() { newForgejoSweepAPI = prev })
	if _, err := s.AdmitClient("widgets"); err != nil {
		t.Fatalf("admit client: %v", err)
	}
	if c := jwtClaims(t, gotToken); c["sub"] != "hive:queue" || c["aud"] != "aud-queue" {
		t.Errorf("queue client token claims = %v, want sub hive:queue and aud aud-queue", c)
	}
	if _, err := s.AdmitClient("gadgets"); err == nil {
		t.Error("a repo on another forge must refuse the queue client")
	}
}

// TestForgejoQueueAdmissionFailsClosedWithoutVerdicts: no review-verdicts.json
// means nothing was ever reviewed, and an unreadable one admits nothing —
// either way the pass stays off rather than labelling unapproved heads.
func TestForgejoQueueAdmissionFailsClosedWithoutVerdicts(t *testing.T) {
	orig := review.ReviewVerdictsPath
	review.ReviewVerdictsPath = filepath.Join(t.TempDir(), "absent", review.ReviewVerdictsFile)
	t.Cleanup(func() { review.ReviewVerdictsPath = orig })
	cfg := forgejoSweepTestConfig()
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		Issuer:        "https://keys.example.com",
		KeyFile:       "/etc/hive/forgejo-jwt.pem",
		Audiences:     map[string]string{"contributor": "aud-c"},
		QueueAudience: "aud-queue",
	}
	s := forgejoSweeperFor(cfg, forgejoSweepDeps{})
	if s.AdmitClient != nil || s.ApprovedVerdict != nil {
		t.Fatal("without review-verdicts.json the pass must stay off (fail closed)")
	}
}
