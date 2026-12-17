package doctor

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

// Field labels of the identity table. They deliberately reuse the self-report
// labels (fleetreport.HiveNameField / fleetreport.SpokeField and the labels in
// fleetreport's evidence table) so a doctor report and a hive self-report read
// as the same document to a maintainer. A maintainer should not have to learn
// a second vocabulary to compare them.
const (
	HiveIDField      = "hive id"
	HiveSlugField    = "hive slug"
	ProjectOrgField  = "project organization"
	ACMMLevelField   = "ACMM level"
	HiveVersionField = "hive version"
	ClusterIDField   = "cluster_id"
	SignalField      = "signal"
	ContributorField = "reported by"
	CheckedField     = "what was checked"
	ReproField       = "repro / evidence"
	CapturedAtField  = "captured at"

	// TitlePrefix starts every issue the doctor files, so an operator can
	// filter them and so a human can tell them from a hive self-report.
	TitlePrefix = "[hive-doctor] "
	// SignalMarkerPrefix is the hidden marker dedupe searches for. It carries
	// the hive id as well as the signal, because the same signal name on two
	// hives is two different problems.
	SignalMarkerPrefix = "<!-- hive-doctor-signal:"
	// unknownValue is the cell used when an optional identity field is unset.
	unknownValue = "—"
)

// Payload is everything the doctor knows about one finding. The required
// fields are the actionable core the origin issue asks for: without hive
// identity, version and the failing signal an in-hive agent cannot start work
// without a follow-up round trip.
type Payload struct {
	// HiveID, HiveSlug, HiveName and SpokeURL identify the hive. HiveID is
	// required; the rest may be empty on a hive that is not hub-managed and
	// render as "—", exactly as a self-report does.
	HiveID   string
	HiveSlug string
	HiveName string
	SpokeURL string
	// ProjectOrg is the project owner named on the self-report.
	ProjectOrg string
	// ACMMLevel is the hive's ACMM level at capture time.
	ACMMLevel int
	// Version and Commit are the running build. Both are required: a report
	// without a version cannot be matched to a change that broke it.
	Version string
	Commit  string
	// ClusterID is the hive's cluster identifier when it has one.
	ClusterID string
	// Signal is one of Sources' signal names. Required.
	Signal string
	// Summary is one sentence naming the failure. Required.
	Summary string
	// Checked lists the diagnostics that were read, in the order they were
	// read, with their outcome. Required: at least one entry.
	Checked []string
	// Repro is the exact command, log pointer or metric that shows the
	// failure. Required.
	Repro string
	// Contributor is the GitHub login of the person whose ClankeR relay ran
	// the doctor. Required: a filed report is attributable to a person.
	Contributor string
	// CapturedAt is when the finding was observed. Zero means the caller did
	// not set it and the body renders the zero time; Filer sets it if unset.
	CapturedAt time.Time
}

// Validate refuses a payload that would file an issue an in-hive agent cannot
// act on. Filer calls it before any write, so a partial report fails closed
// instead of landing.
func (p Payload) Validate() error {
	var missing []string
	if strings.TrimSpace(p.HiveID) == "" {
		missing = append(missing, "hive id")
	}
	if strings.TrimSpace(p.Version) == "" {
		missing = append(missing, "version")
	}
	if strings.TrimSpace(p.Commit) == "" {
		missing = append(missing, "commit")
	}
	if strings.TrimSpace(p.Signal) == "" {
		missing = append(missing, "signal")
	} else if !IsDiagnosticSignal(p.Signal) {
		missing = append(missing, fmt.Sprintf("a known signal (got %q)", p.Signal))
	}
	if strings.TrimSpace(p.Summary) == "" {
		missing = append(missing, "summary")
	}
	if len(p.Checked) == 0 {
		missing = append(missing, "checked")
	}
	if strings.TrimSpace(p.Repro) == "" {
		missing = append(missing, "repro")
	}
	if strings.TrimSpace(p.Contributor) == "" {
		missing = append(missing, "contributor")
	}
	if len(missing) > 0 {
		return fmt.Errorf("hive doctor report is missing %s", strings.Join(missing, ", "))
	}
	return nil
}

// SignalKey is the dedupe identity of a finding: the hive plus the signal.
// It is what a duplicate search matches, so two runs that see the same signal
// on the same hive resolve to the same key regardless of wording.
func (p Payload) SignalKey() string {
	return strings.TrimSpace(p.HiveID) + "::" + strings.TrimSpace(p.Signal)
}

// Title is the issue title. It is stable for a signal on a hive so a search
// by title is useful, and it is not the dedupe mechanism (the marker is).
func (p Payload) Title() string {
	return TitlePrefix + strings.TrimSpace(p.Signal) + ": " + strings.TrimSpace(p.Summary)
}

// Marker is the hidden HTML marker embedded in the body.
func (p Payload) Marker() string {
	return SignalMarkerPrefix + p.SignalKey() + " -->"
}

// Body renders the issue body: the identity table in the self-report's labels,
// the observed signal, what was checked and the repro, then the attribution
// line naming the contributor whose relay ran the doctor.
func (p Payload) Body() string {
	var b strings.Builder
	b.WriteString(p.Marker())
	b.WriteString("\n\n")
	b.WriteString("## Hive doctor report\n\n")
	fmt.Fprintf(&b, "%s\n\n", emptyDash(strings.TrimSpace(p.Summary)))
	b.WriteString("### Identity\n\n| Field | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| %s | %s |\n", HiveIDField, emptyDash(p.HiveID))
	fmt.Fprintf(&b, "| %s | %s |\n", HiveSlugField, emptyDash(p.HiveSlug))
	fmt.Fprintf(&b, "| %s | %s |\n", fleetreport.HiveNameField, emptyDash(p.HiveName))
	fmt.Fprintf(&b, "| %s | %s |\n", fleetreport.SpokeField, fleetreport.SpokeLink(fleetreport.NormalizeHiveName(p.HiveName), p.HiveID, fleetreport.NormalizeSpokeURL(p.SpokeURL)))
	fmt.Fprintf(&b, "| %s | %s |\n", ProjectOrgField, emptyDash(p.ProjectOrg))
	fmt.Fprintf(&b, "| %s | L%d |\n", ACMMLevelField, p.ACMMLevel)
	fmt.Fprintf(&b, "| %s | %s (%s) |\n", HiveVersionField, emptyDash(p.Version), emptyDash(p.Commit))
	fmt.Fprintf(&b, "| %s | %s |\n", ClusterIDField, emptyDash(p.ClusterID))

	b.WriteString("\n### Failing signal\n\n| Field | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| %s | `%s` |\n", SignalField, emptyDash(p.Signal))
	fmt.Fprintf(&b, "| %s | %s |\n", CheckedField, emptyDash(strings.Join(p.Checked, "; ")))
	fmt.Fprintf(&b, "| %s | %s |\n", ReproField, emptyDash(strings.TrimSpace(p.Repro)))
	fmt.Fprintf(&b, "| %s | %s |\n", CapturedAtField, capturedAt(p.CapturedAt))

	b.WriteString("\n### Attribution\n\n")
	fmt.Fprintf(&b, "%s ran the hive doctor as a ClankeR (contributor relay) on their own machine, on this hive's behalf.\n", emptyDash(p.Contributor))
	b.WriteString("The doctor diagnoses and reports. It does not merge, push to another branch, change this hive's configuration, restart or upgrade anything.\n")
	return b.String()
}

func capturedAt(t time.Time) string {
	if t.IsZero() {
		return unknownValue
	}
	return t.UTC().Format(time.RFC3339)
}

func emptyDash(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return unknownValue
	}
	return s
}
