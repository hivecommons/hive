package dashboard

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/crux/skillreg"
	"github.com/hivecommons/hive/pkg/atomicfile"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// Settings → Skills server API (hivecommons/hive#22801, part of #22797): list,
// write and delete the registry skill files in scheduler.SkillsRegistryDir,
// the directory every kick loads (scheduler.PrimeSkills). A saved skill takes
// effect on the next kick with no restart, because the registry is reloaded
// per kick. The list mirrors skillreg.Load file by file, so a file the loader
// drops says why. Writes are owner only and audited with the acting user.

// skillNamePattern is the only name a skill file may be written or deleted
// under. It admits no "/", "\" or "." so a name cannot leave the directory.
var skillNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// skillVersionPattern is the dotted numeric version skillreg compares.
var skillVersionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}$`)

// errSkillNotRegular refuses a write or delete whose target is a symlink or
// any other non-regular file: the API only manages files it writes itself.
var errSkillNotRegular = errors.New("is a symlink or not a regular file; the dashboard only manages regular skill files")

// skillFileView is one *.md file in the skills directory as the loader sees it.
type skillFileView struct {
	File        string   `json:"file"`
	Name        string   `json:"name"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Size        int      `json:"size"`
	Body        string   `json:"body,omitempty"`
	// Loaded is true when skillreg.Load keeps this file's skill.
	Loaded bool `json:"loaded"`
	// SkipReason says why the loader drops the file; empty when Loaded.
	SkipReason string `json:"skipReason,omitempty"`
	// Warnings are loaded-but-degraded conditions: malformed front-matter
	// (defaults used) or a body the kick injection cap always drops.
	Warnings []string `json:"warnings,omitempty"`
}

// skillsListResponse is the GET /api/skills payload.
type skillsListResponse struct {
	Dir          string          `json:"dir"`
	Available    bool            `json:"available"`
	MaxBodyBytes int             `json:"maxBodyBytes"`
	Skills       []skillFileView `json:"skills"`
}

// skillWriteBody is the PUT /api/skills/{name} request. The file's
// front-matter name is always the path name.
type skillWriteBody struct {
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Body        string   `json:"body"`
}

// skillFileFrontMatter is the front-matter a written skill file carries.
type skillFileFrontMatter struct {
	Name        string   `yaml:"name"`
	Version     string   `yaml:"version,omitempty"`
	Description string   `yaml:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty,flow"`
}

func (s *Server) registerSkillsRoutes() {
	s.mux.HandleFunc("GET /api/skills", s.handleSkillsList)
	s.mux.HandleFunc("PUT /api/skills/{name}", s.handleSkillPut)
	s.mux.HandleFunc("DELETE /api/skills/{name}", s.handleSkillDelete)
}

// listSkillFiles reads dir the way skillreg.Load does and reports every
// *.md file with what the loader makes of it. available is false when the
// directory does not exist.
func listSkillFiles(dir string) (views []skillFileView, available bool, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []skillFileView{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	views = []skillFileView{}
	// kept maps name+version to the view whose skill the registry holds:
	// Registry.Add replaces an earlier file with the same name and version.
	kept := map[string]int{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), skillreg.SkillFileExt) {
			continue
		}
		v := skillFileView{File: e.Name(), Name: strings.TrimSuffix(e.Name(), skillreg.SkillFileExt)}
		raw, rErr := os.ReadFile(filepath.Join(dir, e.Name())) // #nosec G304 -- names come from ReadDir of the skills dir.
		if rErr != nil {
			v.SkipReason = "unreadable: " + rErr.Error()
			views = append(views, v)
			continue
		}
		sk, pErr := skillreg.ParseFile(e.Name(), string(raw))
		v.Name, v.Version, v.Description, v.Tags, v.Body = sk.Name, sk.Version, sk.Description, sk.Tags, sk.Body
		v.Size = len(raw)
		if pErr != nil {
			v.Warnings = append(v.Warnings, "malformed front-matter, loaded with the file name and default version: "+pErr.Error())
		}
		if strings.TrimSpace(sk.Name) == "" {
			v.SkipReason = "no skill name: the file name is empty and the front-matter sets no name"
			views = append(views, v)
			continue
		}
		if len(sk.Body) > scheduler.MaxSkillsInjectionBytes {
			v.Warnings = append(v.Warnings, fmt.Sprintf("body is %d bytes, over the %d-byte kick injection cap: it is never injected", len(sk.Body), scheduler.MaxSkillsInjectionBytes))
		}
		key := sk.Name + "\x00" + sk.Version
		if prev, ok := kept[key]; ok {
			views[prev].Loaded = false
			views[prev].SkipReason = fmt.Sprintf("replaced by %s, which defines the same name and version", e.Name())
		}
		v.Loaded = true
		kept[key] = len(views)
		views = append(views, v)
	}
	return views, true, nil
}

// handleSkillsList serves GET /api/skills.
func (s *Server) handleSkillsList(w http.ResponseWriter, r *http.Request) {
	dir := scheduler.SkillsRegistryDir
	views, available, err := listSkillFiles(dir)
	if err != nil {
		jsonError(w, "cannot read skills directory: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, skillsListResponse{
		Dir:          dir,
		Available:    available,
		MaxBodyBytes: scheduler.MaxSkillsInjectionBytes,
		Skills:       views,
	})
}

// skillFilePath validates name and returns its file path, or answers 400.
func skillFilePath(w http.ResponseWriter, name string) (string, bool) {
	if !skillNamePattern.MatchString(name) {
		jsonError(w, fmt.Sprintf("invalid skill name %q: must match %s", name, skillNamePattern), http.StatusBadRequest)
		return "", false
	}
	return filepath.Join(scheduler.SkillsRegistryDir, name+skillreg.SkillFileExt), true
}

// statSkillFile reports whether path exists without following a symlink, and
// refuses anything but a regular file.
func statSkillFile(path string) (exists bool, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return true, errSkillNotRegular
	}
	return true, nil
}

// renderSkillFile builds the file skillreg.ParseFile reads back as exactly
// these fields.
func renderSkillFile(name string, b skillWriteBody) ([]byte, error) {
	fm, err := yaml.Marshal(skillFileFrontMatter{Name: name, Version: b.Version, Description: b.Description, Tags: b.Tags})
	if err != nil {
		return nil, err
	}
	return []byte("---\n" + string(fm) + "---\n" + b.Body + "\n"), nil
}

// normalizeSkillWrite trims the request and returns the first validation error.
func normalizeSkillWrite(b *skillWriteBody) (string, int) {
	b.Body = strings.TrimSpace(b.Body)
	b.Version = strings.TrimSpace(b.Version)
	b.Description = strings.TrimSpace(b.Description)
	tags := make([]string, 0, len(b.Tags))
	for _, t := range b.Tags {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	b.Tags = tags
	switch {
	case b.Body == "":
		return "body is empty", http.StatusBadRequest
	case len(b.Body) > scheduler.MaxSkillsInjectionBytes:
		return fmt.Sprintf("body is %d bytes, over the %d-byte kick injection cap: a skill this large is never injected", len(b.Body), scheduler.MaxSkillsInjectionBytes), http.StatusRequestEntityTooLarge
	case b.Version != "" && !skillVersionPattern.MatchString(b.Version):
		return fmt.Sprintf("invalid version %q: use major[.minor[.patch]] numbers", b.Version), http.StatusBadRequest
	case strings.ContainsAny(b.Description, "\r\n"):
		return "description must be one line", http.StatusBadRequest
	}
	return "", 0
}

// handleSkillPut serves PUT /api/skills/{name}: creates or replaces one skill
// file atomically (temp file then rename, mode 0644).
func (s *Server) handleSkillPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	name := r.PathValue("name")
	path, ok := skillFilePath(w, name)
	if !ok {
		return
	}
	var body skillWriteBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	if msg, code := normalizeSkillWrite(&body); msg != "" {
		jsonError(w, msg, code)
		return
	}
	content, err := renderSkillFile(name, body)
	if err != nil {
		jsonError(w, "cannot render skill file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	exists, err := statSkillFile(path)
	if errors.Is(err, errSkillNotRegular) {
		jsonError(w, name+skillreg.SkillFileExt+" "+err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		jsonError(w, "cannot inspect skill file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.MkdirAll(scheduler.SkillsRegistryDir, 0o755); err != nil {
		jsonError(w, "cannot create skills directory: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := atomicfile.WriteFile(path, content, 0o644); err != nil {
		jsonError(w, "cannot write skill file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	status := "created"
	if exists {
		status = "updated"
	}
	s.auditFromRequest(r, "skill_write", auditDetail("name", name, "status", status, "version", body.Version, "bytes", strconv.Itoa(len(content))), "")
	jsonResponse(w, map[string]any{"status": status, "name": name})
}

// skillReferences lists every config entry that still names skill:
// "skills.default" and "agents.<name>.skills", in that order, agents sorted.
func skillReferences(cfg *config.Config, skill string) []string {
	names := func(list []string) bool {
		for _, n := range list {
			if strings.TrimSpace(n) == skill {
				return true
			}
		}
		return false
	}
	refs := []string{}
	if names(cfg.Skills.Default) {
		refs = append(refs, "skills.default")
	}
	agents := make([]string, 0, len(cfg.Agents))
	for agent, ac := range cfg.Agents {
		if names(ac.Skills) {
			agents = append(agents, agent)
		}
	}
	sort.Strings(agents)
	for _, agent := range agents {
		refs = append(refs, "agents."+agent+".skills")
	}
	return refs
}

// handleSkillDelete serves DELETE /api/skills/{name}. A skill still named by
// skills.default or an agent's skills list is not deleted: the answer is 409
// with every reference, so the operator removes them first.
func (s *Server) handleSkillDelete(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("name")
	path, ok := skillFilePath(w, name)
	if !ok {
		return
	}
	exists, err := statSkillFile(path)
	switch {
	case errors.Is(err, errSkillNotRegular):
		jsonError(w, name+skillreg.SkillFileExt+" "+err.Error(), http.StatusConflict)
		return
	case err != nil:
		jsonError(w, "cannot inspect skill file: "+err.Error(), http.StatusInternalServerError)
		return
	case !exists:
		jsonError(w, "skill not found", http.StatusNotFound)
		return
	}
	// Config names the skill, which is the front-matter name when the file
	// sets one; a file this API wrote always uses the path name.
	skill := name
	if raw, rErr := os.ReadFile(path); rErr == nil { // #nosec G304 -- path is the validated name inside the skills dir.
		if sk, _ := skillreg.ParseFile(name+skillreg.SkillFileExt, string(raw)); strings.TrimSpace(sk.Name) != "" {
			skill = sk.Name
		}
	}
	if refs := skillReferences(s.deps.Config, skill); len(refs) > 0 {
		jsonStatusResponse(w, http.StatusConflict, map[string]any{
			"ok":         false,
			"error":      fmt.Sprintf("skill %q is still named by %s; remove it there first", skill, strings.Join(refs, ", ")),
			"references": refs,
		})
		return
	}
	if err := os.Remove(path); err != nil {
		jsonError(w, "cannot delete skill file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	atomicfile.SyncDir(scheduler.SkillsRegistryDir)
	s.auditFromRequest(r, "skill_delete", auditDetail("name", name, "skill", skill), "")
	jsonResponse(w, map[string]any{"status": "deleted", "name": name})
}
