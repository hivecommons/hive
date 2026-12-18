package dashboard

import (
	"errors"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/skillreg"
	"github.com/hivecommons/hive/pkg/config"
)

// Skills registry API (Settings → Skills).
//
// The skills directory is the same /data/skills the scheduler loads on every
// kick (skillsConventionalDir, status_builder.go). Hosted users have no PVC
// access, so the hive process performs the read, write, and delete over these
// endpoints; nothing here needs a restart because the loader re-reads the
// directory per kick.

// registerSkillsRoutes wires the Settings → Skills surface.
func (s *Server) registerSkillsRoutes() {
	s.mux.HandleFunc("GET /api/config/skills", s.handleSkillsGet)
	s.mux.HandleFunc("GET /api/config/skills/{name}", s.handleSkillFileGet)
	s.mux.HandleFunc("PUT /api/config/skills", s.handleSkillsDeclarationsPut)
	s.mux.HandleFunc("PUT /api/config/skills/{name}", s.handleSkillFilePut)
	s.mux.HandleFunc("DELETE /api/config/skills/{name}", s.handleSkillFileDelete)
	s.registerResolutionRoutes()
}

// agentSkillView is one agent's skills declaration in the Settings tab.
type agentSkillView struct {
	Name   string   `json:"name"`
	Skills []string `json:"skills"`
}

// skillsView is the GET /api/config/skills payload.
type skillsView struct {
	Dir      string               `json:"dir"`
	CapBytes int                  `json:"capBytes"`
	Skills   []skillreg.FileEntry `json:"skills"`
	// SkippedCount is how many listed files the loader will not load. It is
	// the same signal the top-bar Settings badge reads from /api/status.
	SkippedCount int              `json:"skippedCount"`
	Default      []string         `json:"default"`
	Agents       []agentSkillView `json:"agents"`
	// Sources are the skills.sources git locations imported as skill bundles.
	Sources []config.SkillSource `json:"sources"`
}

// buildSkillsView assembles the list and the current declarations. It never
// fails on an absent directory: an empty registry is a valid state.
func (s *Server) buildSkillsView() (skillsView, error) {
	entries, err := skillreg.ListFiles(skillsConventionalDir)
	if err != nil {
		return skillsView{}, err
	}
	if entries == nil {
		entries = []skillreg.FileEntry{}
	}
	skipped := 0
	for _, e := range entries {
		if !e.Loaded {
			skipped++
		}
	}
	view := skillsView{
		Dir:          skillsConventionalDir,
		CapBytes:     skillreg.MaxInjectionBytes,
		Skills:       entries,
		SkippedCount: skipped,
		Default:      []string{},
		Agents:       []agentSkillView{},
		Sources:      []config.SkillSource{},
	}
	if s.deps == nil || s.deps.Config == nil {
		return view, nil
	}
	cfg := s.deps.Config
	view.Default = append(view.Default, cfg.Skills.Default...)
	view.Sources = append(view.Sources, cfg.Skills.Sources...)
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		view.Agents = append(view.Agents, agentSkillView{
			Name:   name,
			Skills: append([]string(nil), cfg.Agents[name].Skills...),
		})
	}
	return view, nil
}

// handleSkillsGet serves GET /api/config/skills.
func (s *Server) handleSkillsGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	view, err := s.buildSkillsView()
	if err != nil {
		jsonError(w, "cannot read the skills directory: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, view)
}

// handleSkillFileGet serves GET /api/config/skills/{name}: the parsed entry
// and its body, for the edit form.
func (s *Server) handleSkillFileGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	entry, body, err := skillreg.ReadFile(skillsConventionalDir, r.PathValue("name"))
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, skillreg.ErrSymlink), errors.Is(err, skillreg.ErrNotRegular):
			code = http.StatusConflict
		case os.IsNotExist(err):
			code = http.StatusNotFound
		}
		jsonError(w, err.Error(), code)
		return
	}
	jsonResponse(w, map[string]any{"skill": entry, "body": body})
}

// skillFileBody is the PUT /api/config/skills/{name} request. The name lives
// in the path; these are the metadata and the body.
type skillFileBody struct {
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Body        string   `json:"body"`
}

// handleSkillFilePut serves PUT /api/config/skills/{name}: create or replace
// one skill file, server-side and atomically.
func (s *Server) handleSkillFilePut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	name := r.PathValue("name")
	if err := skillreg.ValidateSkillName(name); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	var body skillFileBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	entry, err := skillreg.Write(skillsConventionalDir, skillreg.WriteRequest{
		Name:        name,
		Version:     body.Version,
		Description: body.Description,
		Tags:        body.Tags,
		Body:        body.Body,
	})
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, skillreg.ErrSkillTooLarge):
			code = http.StatusRequestEntityTooLarge
		case errors.Is(err, skillreg.ErrInvalidSkillVersion):
			code = http.StatusUnprocessableEntity
		case errors.Is(err, skillreg.ErrSymlink), errors.Is(err, skillreg.ErrNotRegular):
			code = http.StatusConflict
		}
		jsonError(w, err.Error(), code)
		return
	}
	s.auditFromRequest(r, "config_skills",
		auditDetail("action", "write", "skill", name, "bytes", strconv.Itoa(entry.BodyBytes)), "")
	jsonResponse(w, map[string]any{"ok": true, "skill": entry})
}

// handleSkillFileDelete serves DELETE /api/config/skills/{name}. A skill any
// agent or skills.default still names is a conflict that lists the referrers,
// so a declaration is never left dangling silently.
func (s *Server) handleSkillFileDelete(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	name := r.PathValue("name")
	if err := skillreg.ValidateSkillName(name); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	refs, inDefault := s.skillReferences(name)
	if len(refs) > 0 || inDefault {
		msg := "skill " + name + " is still declared"
		if len(refs) > 0 {
			msg += " by: " + strings.Join(refs, ", ")
		}
		if inDefault {
			msg += "; it is also in skills.default"
		}
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":                  false,
			"error":               msg + " — remove the declaration first",
			"referencingAgents":   refs,
			"referencedByDefault": inDefault,
		})
		return
	}
	if err := skillreg.Delete(skillsConventionalDir, name); err != nil {
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, skillreg.ErrInvalidSkillName):
			code = http.StatusBadRequest
		case errors.Is(err, skillreg.ErrSymlink), errors.Is(err, skillreg.ErrNotRegular):
			code = http.StatusConflict
		case os.IsNotExist(err):
			code = http.StatusNotFound
		}
		jsonError(w, err.Error(), code)
		return
	}
	s.auditFromRequest(r, "config_skills", auditDetail("action", "delete", "skill", name), "")
	okResponse(w, nil)
}

// skillReferences returns the agents whose config names skill, and whether
// skills.default does.
func (s *Server) skillReferences(name string) (agents []string, inDefault bool) {
	if s.deps == nil || s.deps.Config == nil {
		return nil, false
	}
	cfg := s.deps.Config
	for _, skill := range cfg.Skills.Default {
		if strings.TrimSpace(skill) == name {
			inDefault = true
			break
		}
	}
	names := make([]string, 0, len(cfg.Agents))
	for agentName := range cfg.Agents {
		names = append(names, agentName)
	}
	sort.Strings(names)
	for _, agentName := range names {
		for _, skill := range cfg.Agents[agentName].Skills {
			if strings.TrimSpace(skill) == name {
				agents = append(agents, agentName)
				break
			}
		}
	}
	return agents, inDefault
}

// skillsDeclarationsBody is the PUT /api/config/skills request. A nil field
// means "leave unchanged"; an explicit empty list clears it.
type skillsDeclarationsBody struct {
	Default *[]string             `json:"default"`
	Agents  map[string][]string   `json:"agents"`
	Sources *[]config.SkillSource `json:"sources"`
}

// handleSkillsDeclarationsPut serves PUT /api/config/skills: it writes
// skills.default and agents.<name>.skills through the same hive.yaml save path
// every other config write uses, auditing the change and rolling back on a
// failed save.
func (s *Server) handleSkillsDeclarationsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body skillsDeclarationsBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	for name := range body.Agents {
		if _, ok := cfg.Agents[name]; !ok {
			jsonError(w, "unknown agent: "+name, http.StatusBadRequest)
			return
		}
	}

	if body.Sources != nil {
		seen := map[string]bool{}
		for _, src := range *body.Sources {
			if err := (skillreg.Source{Name: src.Name, URL: src.URL, Ref: src.Ref, Path: src.Path}).Validate(); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			if seen[src.Name] {
				jsonError(w, "duplicate skills source name: "+src.Name, http.StatusBadRequest)
				return
			}
			seen[src.Name] = true
		}
	}

	// Snapshot the declarations the body touches so a failed save restores the
	// live config instead of holding a value hive.yaml does not contain.
	oldDefault := append([]string(nil), cfg.Skills.Default...)
	oldAgents := make(map[string][]string, len(body.Agents))
	for name := range body.Agents {
		oldAgents[name] = append([]string(nil), cfg.Agents[name].Skills...)
	}
	oldSources := append([]config.SkillSource(nil), cfg.Skills.Sources...)
	if body.Sources != nil {
		cfg.Skills.Sources = append([]config.SkillSource(nil), *body.Sources...)
	}
	if body.Default != nil {
		cfg.Skills.Default = cleanSkillNames(*body.Default)
	}
	for name, skills := range body.Agents {
		ac := cfg.Agents[name]
		ac.Skills = cleanSkillNames(skills)
		cfg.Agents[name] = ac
	}

	if code, err := s.saveConfigStrict(); err != nil {
		cfg.Skills.Default = oldDefault
		cfg.Skills.Sources = oldSources
		for name, skills := range oldAgents {
			ac := cfg.Agents[name]
			ac.Skills = skills
			cfg.Agents[name] = ac
		}
		jsonError(w, "failed to save config; no change applied: "+err.Error(), code)
		return
	}
	s.auditFromRequest(r, "config_skills",
		auditDetail("action", "declarations",
			"default", strings.Join(cfg.Skills.Default, ","),
			"agents", strings.Join(sortedAgentNames(body.Agents), ",")), "")
	view, err := s.buildSkillsView()
	if err != nil {
		okResponse(w, nil)
		return
	}
	jsonResponse(w, view)
}

// cleanSkillNames trims, drops empties, and de-duplicates a declaration list,
// preserving order. It deliberately does NOT apply the file-name pattern: a
// declaration may name a repo-local skill that is not in /data/skills.
func cleanSkillNames(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, name := range in {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func sortedAgentNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
