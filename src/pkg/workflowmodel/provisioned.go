package workflowmodel

import (
	"strings"
	"time"
)

// ProvisionedLabels is what the stage engine remembers having created in
// one repository for a bound model (hivecommons/hive#17620, RFC phase 4
// follow-up): the model's identity at the time and the label names it
// provisioned. A later pass — in this process or the next — diffs it
// against the current binding to find labels that are stale, and only a
// label named here is ever a candidate for deletion.
type ProvisionedLabels struct {
	// Repo is the lower-cased owner/name.
	Repo    string `json:"repo"`
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Hash    string `json:"hash,omitempty"`
	// Labels are the model labels the engine created or recoloured, in
	// declaration order, plus any stale label a previous pass kept because
	// it was still in use.
	Labels []string `json:"labels"`
	// Owners maps a lower-cased label in Labels to the workflow
	// (name@version) that provisioned it, so a label kept past a rebinding
	// stays the previous workflow's: its clean-up follows that workflow's
	// label_gc and is audited under its name (hivecommons/hive#28680). A
	// label with no entry, as in a record written before Owners, belongs to
	// the record's own Name@Version.
	Owners    map[string]string `json:"owners,omitempty"`
	UpdatedAt time.Time         `json:"updatedAt,omitzero"`
}

// Key is the record's own workflow, name@version, or "" for none.
func (p ProvisionedLabels) Key() string {
	if p.Name == "" {
		return ""
	}
	return p.Name + "@" + p.Version
}

// OwnerOf is the workflow (name@version) that provisioned label, or "" when
// the record names none.
func (p ProvisionedLabels) OwnerOf(label string) string {
	if o := p.Owners[strings.ToLower(label)]; o != "" {
		return o
	}
	return p.Key()
}

// ProvisionedStore persists ProvisionedLabels per repository. The workflow
// store (pkg/workflowmodel/store) implements it on the data volume; the
// engine runs with nil when no store is wired and then never deletes.
type ProvisionedStore interface {
	// LoadProvisioned returns the record for repo, or nil (no error) when
	// none has been written.
	LoadProvisioned(repo string) (*ProvisionedLabels, error)
	SaveProvisioned(rec ProvisionedLabels) error
	DeleteProvisioned(repo string) error
}
