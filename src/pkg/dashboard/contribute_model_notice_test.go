package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// renderContributeLandingWithHub renders /contribute with the hub settings
// adjusted by set, and returns the whole page plus its Onboarding tab panel.
func renderContributeLandingWithHub(t *testing.T, set func(h *config.HubConfig)) (page, onboarding string) {
	t.Helper()
	srv := newFullServer(t)
	set(&srv.deps.Config.Hub)
	req := httptest.NewRequest(http.MethodGet, "/contribute", nil)
	rec := httptest.NewRecorder()
	srv.handleContributeLanding(rec, req)
	page = rec.Body.String()
	start := strings.Index(page, `id="tab-onboarding"`)
	if start < 0 {
		t.Fatal("rendered page has no Onboarding tab panel")
	}
	onboarding = page[start:]
	if end := strings.Index(onboarding, `<div class="tab-panel" `); end > 0 {
		onboarding = onboarding[:end]
	}
	return page, onboarding
}

const modelNoticeRequestLine = "Want to use a different model?"

// TestContributeOnboardingShowsAcceptedModels is the #24110 acceptance case:
// with an enforced allowlist and a low floor, the Onboarding tab names the
// accepted models, the floor and the request line, before the setup steps.
func TestContributeOnboardingShowsAcceptedModels(t *testing.T) {
	page, onboarding := renderContributeLandingWithHub(t, func(h *config.HubConfig) {
		h.ContributeAllowModels = []string{"/claude-(opus|sonnet)-5/"}
		h.ContributeRejectUnknownModels = true
		h.ContributeAcceptedModelNames = []string{"Claude Opus 5", "Claude Sonnet 5"}
		h.ContributeMinReasoningEffort = "low"
	})
	for _, want := range []string{
		`id="onboarding-accepted-models"`,
		`<strong>Models this hive accepts:</strong> Claude Opus 5, Claude Sonnet 5.`,
		`Minimum reasoning effort: <strong>low</strong>.`,
		modelNoticeRequestLine,
		`href="https://github.com/testorg/testrepo/issues/new?title=Contributor+model+request%3A+"`,
		`Put in a request with a maintainer.</a>`,
	} {
		if !strings.Contains(onboarding, want) {
			t.Errorf("Onboarding tab missing %q", want)
		}
	}
	if n, s := strings.Index(onboarding, `id="onboarding-accepted-models"`), strings.Index(onboarding, `<div class="steps">`); n < 0 || s < 0 || n > s {
		t.Errorf("accepted-models notice must come before the setup steps (notice at %d, steps at %d)", n, s)
	}
	if strings.Contains(onboarding, "/claude-(opus|sonnet)-5/") {
		t.Error("Onboarding tab shows the raw pattern although display names are set")
	}
	if !strings.Contains(page, `id="ops-accepted-models"`) {
		t.Error("Operations tab missing the accepted-models notice")
	}
	if strings.Contains(page, "{{ACCEPTED_MODELS_") {
		t.Error("an accepted-models sentinel was left unsubstituted")
	}
}

func TestContributeNoticesHideRegexWithoutReadableNames(t *testing.T) {
	const pattern = `/^claude-(opus|sonnet)-\d+$/`
	page, onboarding := renderContributeLandingWithHub(t, func(h *config.HubConfig) {
		h.ContributeAllowModels = []string{pattern}
		h.ContributeRejectUnknownModels = true
		h.ContributeMinReasoningEffort = "low"
	})
	opsStart := strings.Index(page, `id="ops-accepted-models"`)
	if opsStart < 0 {
		t.Fatal("Operations tab missing the accepted-models notice")
	}
	ops := strings.SplitN(page[opsStart:], "</div>", 2)[0]
	for surface, content := range map[string]string{"Onboarding": onboarding, "Operations": ops} {
		if !strings.Contains(content, "This hive accepts only certain models. Ask a maintainer which ones.") ||
			!strings.Contains(content, `href="https://github.com/testorg/testrepo/issues/new?title=Contributor+model+request%3A+"`) ||
			!strings.Contains(content, `Minimum reasoning effort: <strong>low</strong>.`) {
			t.Errorf("%s should show the generic notice, request link, and effort floor", surface)
		}
	}
	if strings.Contains(page, pattern) {
		t.Error("the contributor page exposes the raw regex")
	}
}

func TestModelFilterSettingsWarnAboutHiddenRegex(t *testing.T) {
	srv := newFullServer(t)
	hub := &srv.deps.Config.Hub
	for _, tc := range []struct {
		name, pattern string
		reject        bool
		names         []string
		warn          bool
	}{
		{"enforced regex without names", ` /^claude-(opus|sonnet)-\d+$/ `, true, nil, true},
		{"blank names", `/claude-\d+/`, true, []string{" \t"}, true},
		{"rejection off", `/claude-\d+/`, false, nil, false},
		{"regex listed in full", `/^claude-(opus|sonnet)-5$/`, true, nil, false},
		{"simple pattern", "anthropic/claude-opus-5*", true, nil, false},
		{"readable name", `/claude-\w+-\d+/`, true, []string{"Claude Opus 5"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub.ContributeAllowModels = []string{tc.pattern}
			hub.ContributeRejectUnknownModels = tc.reject
			hub.ContributeAcceptedModelNames = tc.names
			data := decodeGovernorConfigGet(t, srv)["hub"].(map[string]any)
			warning, _ := data["contribute_model_names_warning"].(string)
			if tc.warn != (warning != "") || tc.warn && !strings.Contains(warning, "Accepted models shown to contributors") {
				t.Errorf("model names warning = %q, want warning: %t", warning, tc.warn)
			}
		})
	}
}

func TestContributeOnboardingAcceptedModelsFallsBackToPatterns(t *testing.T) {
	_, onboarding := renderContributeLandingWithHub(t, func(h *config.HubConfig) {
		h.ContributeAllowModels = []string{"claude-opus-5*"}
		h.ContributeRejectUnknownModels = true
	})
	if !strings.Contains(onboarding, `<strong>Models this hive accepts:</strong> <code>claude-opus-5*</code>.`) {
		t.Error("with no display names the notice should list the allowlist patterns")
	}
	if !strings.Contains(onboarding, modelNoticeRequestLine) {
		t.Error("request line missing")
	}
}

// TestContributeOnboardingHidesModelsWhenNotEnforced: with an empty allowlist
// or with rejection off every model is admitted, so the page must not list
// models; the effort floor is enforced separately and still shows.
func TestContributeOnboardingHidesModelsWhenNotEnforced(t *testing.T) {
	cases := []struct {
		name string
		set  func(h *config.HubConfig)
	}{
		{"empty allowlist", func(h *config.HubConfig) {
			h.ContributeRejectUnknownModels = true
			h.ContributeAcceptedModelNames = []string{"Claude Opus 5"}
			h.ContributeMinReasoningEffort = "low"
		}},
		{"rejection off", func(h *config.HubConfig) {
			h.ContributeAllowModels = []string{"claude-opus-5*"}
			h.ContributeAcceptedModelNames = []string{"Claude Opus 5"}
			h.ContributeMinReasoningEffort = "low"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, onboarding := renderContributeLandingWithHub(t, c.set)
			for _, bad := range []string{"Models this hive accepts", "Claude Opus 5", modelNoticeRequestLine} {
				if strings.Contains(onboarding, bad) {
					t.Errorf("unenforced allowlist must not show %q", bad)
				}
			}
			if !strings.Contains(onboarding, `<strong>Minimum reasoning effort:</strong> low.`) {
				t.Error("effort floor should still show when the model list is not enforced")
			}
		})
	}
}

func TestContributeOnboardingNoNoticeWithoutModelsOrFloor(t *testing.T) {
	page, _ := renderContributeLandingWithHub(t, func(h *config.HubConfig) {
		h.ContributeAllowModels = []string{"claude-opus-5*"}
	})
	if strings.Contains(page, "accepted-models") {
		t.Error("no notice should render when every model is accepted and there is no floor")
	}
}

// TestContributeModelNoticeEscapesConfiguredValues: owner-entered names land
// in HTML and in the page's format string, so markup is escaped and a "%"
// renders literally instead of as a formatting verb.
func TestContributeModelNoticeEscapesConfiguredValues(t *testing.T) {
	page, onboarding := renderContributeLandingWithHub(t, func(h *config.HubConfig) {
		h.ContributeAllowModels = []string{"*"}
		h.ContributeRejectUnknownModels = true
		h.ContributeAcceptedModelNames = []string{"<b>Model</b> 100%"}
		h.ContributeModelRequestURL = "https://example.com/request?a=1&b=2"
	})
	if !strings.Contains(onboarding, "&lt;b&gt;Model&lt;/b&gt; 100%.") {
		t.Error("display name not HTML-escaped or its % was mangled")
	}
	if !strings.Contains(onboarding, `href="https://example.com/request?a=1&amp;b=2"`) {
		t.Error("configured request link not used or not escaped")
	}
	if strings.Contains(page, "%!") {
		t.Error("a configured value produced a fmt formatting error in the page")
	}
}

func TestContributeAdmissionPolicyCarriesModelNotice(t *testing.T) {
	srv := newFullServer(t)
	srv.deps.Config.Hub.ContributeAllowModels = []string{"claude-opus-5*"}
	srv.deps.Config.Hub.ContributeRejectUnknownModels = true
	srv.deps.Config.Hub.ContributeAcceptedModelNames = []string{"Claude Opus 5"}
	srv.deps.Config.Hub.ContributeAllowModels = append(srv.deps.Config.Hub.ContributeAllowModels, `/^claude-(opus|sonnet)-5$/`)
	policy := srv.buildContributeAdmissionPolicy()
	if len(policy.AllowModels) != 1 || policy.AllowModels[0] != "claude-opus-5*" {
		t.Errorf("policy allow_models = %v, want only the simple pattern", policy.AllowModels)
	}
	n := policy.ModelNotice
	if !n.ModelsEnforced || n.ModelsArePatterns || len(n.Models) != 1 || n.Models[0] != "Claude Opus 5" {
		t.Errorf("policy model_notice = %+v, want the enforced display names", n)
	}
	if n.RequestURL == "" {
		t.Error("policy model_notice should carry the default request link")
	}
}
