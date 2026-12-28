package dashboard

import (
	"html"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// contributeModelNotice is the accepted-models notice for this hive, built
// from the live hub settings on every call (hivecommons/hive#24110). The
// contributor page, the Operations policy card and the relay's rejection
// message all read it, so they always say the same thing.
func (s *Server) contributeModelNotice() config.ContributeModelNotice {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.ContributeModelNotice{}
	}
	cfg := s.deps.Config
	return cfg.HubView().ContributeModelNotice(acmmKnowledgePrimaryRepo(cfg))
}

// modelRejection is the auth_failed message for a model the hive does not
// accept. While the allowlist is enforced it names the accepted models the way
// /contribute does (the owner's readable names when set) and where to request
// another. The connect-time check and a pending relay's later report both send
// it, so a refused relay reads the same notice either way.
func (h *ContributeWSHub) modelRejection(model string) WSMessage {
	msg := WSMessage{Type: "auth_failed", Reason: modelRefusalReason(model)}
	if notice := h.server.contributeModelNotice(); notice.ModelsEnforced {
		msg.AcceptedModels = notice.Models
		msg.AcceptedModelsArePatterns = notice.ModelsArePatterns
		msg.ModelGuidance = notice.ModelGuidance
		msg.ModelRequestURL = notice.RequestURL
		msg.MinReasoningEffort = notice.MinReasoningEffort
	}
	return msg
}

// contributeModelNoticeHTML renders n as a note for the /contribute page. It
// returns "" when there is nothing to say (every model accepted, no floor).
// Every configured value is HTML-escaped here.
func contributeModelNoticeHTML(n config.ContributeModelNotice, id string) string {
	if n.Empty() {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div id="` + html.EscapeString(id) + `" class="cc-audit-share cc-model-notice" role="note">`)
	if n.ModelsEnforced {
		b.WriteString(`<p>`)
		if n.ModelGuidance != "" {
			b.WriteString(html.EscapeString(n.ModelGuidance))
		}
		if len(n.Models) > 0 {
			if n.ModelGuidance == "" {
				b.WriteString(`<strong>Models this hive accepts:</strong> `)
			} else {
				b.WriteString(` <strong>Examples of accepted model patterns:</strong> `)
			}
			for i, m := range n.Models {
				if i > 0 {
					b.WriteString(", ")
				}
				if n.ModelsArePatterns {
					b.WriteString(`<code>` + html.EscapeString(m) + `</code>`)
				} else {
					b.WriteString(html.EscapeString(m))
				}
			}
			b.WriteString(".")
		}
		if n.MinReasoningEffort != "" {
			b.WriteString(` Minimum reasoning effort: <strong>` + html.EscapeString(n.MinReasoningEffort) + `</strong>.`)
		}
		b.WriteString(`</p><p class="cc-model-request">Want to use a different model? `)
		if n.RequestURL != "" {
			b.WriteString(`<a href="` + html.EscapeString(n.RequestURL) + `" target="_blank" rel="noopener noreferrer">Put in a request with a maintainer.</a>`)
		} else {
			b.WriteString(`Put in a request with a maintainer.`)
		}
		b.WriteString(`</p>`)
	} else {
		b.WriteString(`<p><strong>Minimum reasoning effort:</strong> ` + html.EscapeString(n.MinReasoningEffort) + `. Relays running below it are refused at connect time.</p>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

// fmtLiteral escapes s for use inside a fmt format string, which is how the
// /contribute template takes pre-pass substitutions: a "%" in a configured
// model name must not become a formatting verb.
func fmtLiteral(s string) string {
	return strings.ReplaceAll(s, "%", "%%")
}

// contributeModelNamesUnmatched lists the owner's display names that no
// allowlist pattern admits (hivecommons/hive#24110), for the Model Filter
// drift warning.
func contributeModelNamesUnmatched(h config.HubConfig) []string {
	names, _ := h.ContributeAcceptedModelNamesDrift()
	return names
}

// contributeModelPatternsUncovered lists the allowlist patterns that admit
// none of the owner's display names, for the Model Filter drift warning.
func contributeModelPatternsUncovered(h config.HubConfig) []string {
	_, patterns := h.ContributeAcceptedModelNamesDrift()
	return patterns
}
