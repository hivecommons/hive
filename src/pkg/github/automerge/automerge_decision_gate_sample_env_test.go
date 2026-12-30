package automerge

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/intent"
)

// The two backend/.env.example changes that waited at 085 for a person on
// Danathar's hive (hivecommons/hive#28739).
const (
	tududi951Patch = `@@ -108,7 +108,7 @@ TUDUDI_HOSTED_MODE=false
 # product paths on them redirect to FRONTEND_URL. Empty = never served.
 # TUDUDI_LANDING_HOSTS=tududi.com,www.tududi.com
 # TUDUDI_LANDING_URL=https://tududi.com
-# TUDUDI_LANDING_PRICING_JSON={"monthly":5,"annual":49,"standard":99,"business":499,"launchActive":true}
+# TUDUDI_LANDING_PRICING_JSON={"monthly":5,"annual":49,"standard":99,"business":499,"launchActive":true,"next":null}

 # Blog (docs/23-blog.md). Hostnames that serve the blog at their root, and`
	tududi967Patch = `@@ -120,6 +120,8 @@ TUDUDI_HOSTED_MODE=false
 # TUDUDI_VISIT_TRACKING=false
 # Most visits recorded per day (default 100000); one visitor is capped at 200.
 # TUDUDI_VISIT_DAILY_CAP=100000
+# Opens GET /api/churn-report (totals only) to this bearer token; unset = off
+# TUDUDI_CHURN_REPORT_TOKEN=

 # Trust Proxy Configuration`
	secretSamplePatch = `@@ -1,2 +1,3 @@
 # Copy to .env
+GITHUB_TOKEN=ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8
 PORT=3000`
	passwordSamplePatch = `@@ -1,2 +1,3 @@
 # Copy to .env
+DB_PASSWORD=hunter2
 PORT=3000`
)

// A trusted author's PR that touches a credential path only through a sample
// env file is not held for a person when the change adds no secret. A real
// env file, a sample file that gains a secret-looking value, and a sample
// file whose diff cannot be read are still held.
func TestTrustedAuthorSweepSampleEnvFileDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		file     string
		patch    string
		noPatch  bool
		wantHeld bool
	}{
		{name: "tududi#951 comment edit in .env.example", file: "backend/.env.example", patch: tududi951Patch},
		{name: "tududi#967 empty token comment in .env.example", file: "backend/.env.example", patch: tududi967Patch},
		{name: ".env.sample placeholder", file: ".env.sample", patch: "@@ -1 +1,2 @@\n PORT=3000\n+API_KEY=<your-api-key>"},
		{name: "real .env", file: "backend/.env", patch: tududi967Patch, wantHeld: true},
		{name: "environment .env.production", file: ".env.production", patch: tududi967Patch, wantHeld: true},
		{name: "sample gains a GitHub token", file: "backend/.env.example", patch: secretSamplePatch, wantHeld: true},
		{name: "sample gains a password value", file: ".env.template", patch: passwordSamplePatch, wantHeld: true},
		{name: "sample diff unreadable", file: "backend/.env.example", noPatch: true, wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := trustedSweepFixture{}
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			front := &decisionFront{files: []string{tc.file, "src/a.go"}}
			if !tc.noPatch {
				front.patches = map[string]string{tc.file: tc.patch}
			}
			srv := newDecisionFront(t, api.URL, front)
			defer srv.Close()

			engine, policy := newDecisionTrustedEngine(srv.URL, decisionGateOn())
			_, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			held := reason == autoMergeReasonSensitivePathDecision
			if held != tc.wantHeld {
				t.Fatalf("reason = %q, merges = %d; held = %v, want %v", reason, fx.merges, held, tc.wantHeld)
			}
			if held && fx.merges != 0 {
				t.Fatalf("held PR merged %d times", fx.merges)
			}
		})
	}
}

func TestSampleEnvChangeHasNoSecret(t *testing.T) {
	for _, tc := range []struct {
		name string
		file intent.ChangedFile
		want bool
	}{
		{name: "comment only", file: intent.ChangedFile{Filename: ".env.example", Patch: tududi967Patch}, want: true},
		{name: "deleted sample without a patch", file: intent.ChangedFile{Filename: ".env.example", Status: "removed"}, want: true},
		{name: "environment sample", file: intent.ChangedFile{Filename: "deploy/.env.production.example", Patch: "+LOG_LEVEL=debug"}, want: true},
		{name: "not a sample", file: intent.ChangedFile{Filename: ".env.local", Patch: "+# comment"}},
		{name: "renamed from a real env file", file: intent.ChangedFile{Filename: ".env.example", PreviousFilename: ".env", Patch: "+# comment"}},
		{name: "commented-out real token", file: intent.ChangedFile{Filename: ".env.example", Patch: "+# GITHUB_TOKEN=ghp_A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"}},
		{name: "long random word", file: intent.ChangedFile{Filename: ".env.example", Patch: "+SOMETHING=q8Zr2LmX0vT9wPa7Kd3sYb6N"}},
		{name: "URL with a password", file: intent.ChangedFile{Filename: ".env.example", Patch: "+DATABASE_URL=postgres://app:s3cr3tpw@db:5432/app"}},
		{name: "private key block", file: intent.ChangedFile{Filename: ".env.example", Patch: "+-----BEGIN RSA PRIVATE KEY-----"}},
		{name: "upper-case name with digits is not a token", file: intent.ChangedFile{Filename: ".env.example", Patch: "+# S3_UPLOAD_BUCKET_NAME_FOR_V2_EXPORTS="}, want: true},
		{name: "URL placeholder password", file: intent.ChangedFile{Filename: ".env.example", Patch: "+DATABASE_URL=postgres://app:<password>@db:5432/app"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sampleEnvChangeHasNoSecret(tc.file); got != tc.want {
				t.Fatalf("sampleEnvChangeHasNoSecret(%+v) = %v, want %v", tc.file, got, tc.want)
			}
		})
	}
}
