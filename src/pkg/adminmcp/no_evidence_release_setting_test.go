package adminmcp

import (
	"context"
	"testing"
)

// governor.claims.no_evidence_release_s is writable through
// governor.feature_settings, matching the dashboard's Features control.
func TestFeatureSettingsNoEvidenceRelease(t *testing.T) {
	preview, err := featureSettingsOp{}.Preview(context.Background(), map[string]any{"claimsNoEvidenceRelease": "45m"})
	if err != nil {
		t.Fatalf("preview of claimsNoEvidenceRelease was refused: %v", err)
	}
	if body := preview.Request.Body.(map[string]any); body["claimsNoEvidenceRelease"] != "45m" {
		t.Fatalf("body = %#v, want claimsNoEvidenceRelease 45m", body)
	}
}

// So is governor.claims.idle_draft_release_s.
func TestFeatureSettingsIdleDraftRelease(t *testing.T) {
	preview, err := featureSettingsOp{}.Preview(context.Background(), map[string]any{"claimsIdleDraftRelease": "90m"})
	if err != nil {
		t.Fatalf("preview of claimsIdleDraftRelease was refused: %v", err)
	}
	if body := preview.Request.Body.(map[string]any); body["claimsIdleDraftRelease"] != "90m" {
		t.Fatalf("body = %#v, want claimsIdleDraftRelease 90m", body)
	}
}

// So is governor.claims.no_evidence_release_large_s.
func TestFeatureSettingsNoEvidenceReleaseLarge(t *testing.T) {
	preview, err := featureSettingsOp{}.Preview(context.Background(), map[string]any{"claimsNoEvidenceReleaseLarge": "60m"})
	if err != nil {
		t.Fatalf("preview of claimsNoEvidenceReleaseLarge was refused: %v", err)
	}
	if body := preview.Request.Body.(map[string]any); body["claimsNoEvidenceReleaseLarge"] != "60m" {
		t.Fatalf("body = %#v, want claimsNoEvidenceReleaseLarge 60m", body)
	}
}
