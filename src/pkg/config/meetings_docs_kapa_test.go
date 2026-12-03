package config

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMeetingsDocsKapaConfig(t *testing.T) {
	var m MeetingsConfig
	if m.DocsKapaSiteID() != "" || m.DocsKapaURL() != DefaultMeetingsDocsKapaURL || m.DocsKapaAPIKeyFile() != DefaultMeetingsDocsKapaAPIKeyFile {
		t.Fatalf("defaults: site %q url %q file %q", m.DocsKapaSiteID(), m.DocsKapaURL(), m.DocsKapaAPIKeyFile())
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("unset docs_kapa must validate: %v", err)
	}
	m = MeetingsConfig{Enabled: true, DocsKapa: MeetingsDocsKapaConfig{SiteID: "ws-1", IntegrationID: "integ-1", URL: "https://docs.example/"}}
	if m.DocsKapaSiteID() != "ws-1" || m.DocsKapaIntegrationID() != "integ-1" || m.DocsKapaURL() != "https://docs.example" {
		t.Fatalf("yaml values: site %q integration %q url %q", m.DocsKapaSiteID(), m.DocsKapaIntegrationID(), m.DocsKapaURL())
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	t.Setenv(MeetingsDocsKapaSiteIDEnv, "ws-env")
	t.Setenv(MeetingsDocsKapaIntegrationIDEnv, "integ-env")
	t.Setenv(MeetingsDocsKapaURLEnv, "https://env.docs/")
	t.Setenv(MeetingsDocsKapaAPIKeyFileEnv, "/env/dk")
	if m.DocsKapaSiteID() != "ws-env" || m.DocsKapaIntegrationID() != "integ-env" || m.DocsKapaURL() != "https://env.docs" || m.DocsKapaAPIKeyFile() != "/env/dk" {
		t.Fatalf("env overrides: site %q integration %q url %q file %q", m.DocsKapaSiteID(), m.DocsKapaIntegrationID(), m.DocsKapaURL(), m.DocsKapaAPIKeyFile())
	}
}

func TestMeetingsDocsKapaYAMLKeys(t *testing.T) {
	src := `
enabled: true
docs_kapa: {site_id: ws-1, integration_id: integ-1, url: "https://docs.example", api_key_file: /data/secrets/dk}
`
	var m MeetingsConfig
	if err := yaml.Unmarshal([]byte(src), &m); err != nil {
		t.Fatal(err)
	}
	if m.DocsKapa.SiteID != "ws-1" || m.DocsKapa.IntegrationID != "integ-1" || m.DocsKapa.URL != "https://docs.example" || m.DocsKapa.APIKeyFile != "/data/secrets/dk" {
		t.Fatalf("yaml keys not decoded: %+v", m.DocsKapa)
	}
}

func TestMeetingsDocsKapaValidate(t *testing.T) {
	for _, c := range []struct {
		name string
		m    MeetingsConfig
		want string
	}{
		{"scheme", MeetingsConfig{DocsKapa: MeetingsDocsKapaConfig{URL: "ftp://docs"}}, "http(s)"},
		{"creds", MeetingsConfig{DocsKapa: MeetingsDocsKapaConfig{URL: "https://u:p@docs"}}, "credentials"},
		{"site id path", MeetingsConfig{DocsKapa: MeetingsDocsKapaConfig{SiteID: "a/b"}}, "site_id"},
		{"site id space", MeetingsConfig{DocsKapa: MeetingsDocsKapaConfig{SiteID: "a b"}}, "site_id"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.m.Enabled = true
			if err := c.m.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Validate = %v, want an error containing %q", err, c.want)
			}
			c.m.Enabled = false
			if err := c.m.Validate(); err != nil {
				t.Fatalf("a disabled block must validate, got %v", err)
			}
		})
	}
}

func TestMeetingsDocsKapaAPIKey(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	file := filepath.Join(dir, "secrets", "docs")
	m := MeetingsConfig{DocsKapa: MeetingsDocsKapaConfig{SiteID: "ws-1", APIKeyFile: file}}
	if v, err := m.DocsKapaAPIKey(ctx); err != nil || v != "" {
		t.Fatalf("missing file: %q, %v; want empty and no error", v, err)
	}
	if err := WriteMeetingsSecret(ctx, file, "  docs-key \n"); err != nil {
		t.Fatal(err)
	}
	if v, err := m.DocsKapaAPIKey(ctx); err != nil || v != "docs-key" {
		t.Fatalf("DocsKapaAPIKey = %q, %v", v, err)
	}
	t.Setenv(MeetingsDocsKapaAPIKeyEnv, "from-env")
	if v, _ := m.DocsKapaAPIKey(ctx); v != "from-env" {
		t.Fatalf("env key must win, got %q", v)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("secret file: %v", err)
	}
}
