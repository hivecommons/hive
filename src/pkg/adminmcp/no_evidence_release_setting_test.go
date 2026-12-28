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
