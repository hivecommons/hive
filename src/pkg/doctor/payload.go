package doctor

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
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
// Both parts are reduced to a safe alphabet, so a hive id cannot smuggle
// "::" or an HTML comment into the key and redirect dedupe to another signal.
func (p Payload) SignalKey() string {
	return safeKeyPart(p.HiveID) + "::" + safeKeyPart(p.Signal)
}

// Title is the issue title. It is stable for a signal on a hive so a search
// by title is useful, and it is not the dedupe mechanism (the marker is).
// The summary is an agent-written sentence, so it is reduced to one line.
func (p Payload) Title() string {
	return TitlePrefix + safeKeyPart(p.Signal) + ": " + singleLine(p.Summary)
}

// MarkerForSignalKey is the marker a sink searches for. It is exported so a
// sink and the filer agree on the exact bytes without reimplementing the rule.
func MarkerForSignalKey(signalKey string) string {
	return SignalMarkerPrefix + signalKey + " -->"
}

// Marker is the hidden HTML marker embedded in the body. It is built only from
// SignalKey, whose parts are already reduced to safe characters, so no
// contributor-controlled text can plant a second marker.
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
	fmt.Fprintf(&b, "%s\n\n", emptyDash(markdownCell(p.Summary)))
	b.WriteString("### Identity\n\n| Field | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| %s | %s |\n", HiveIDField, emptyDash(markdownCell(p.HiveID)))
	fmt.Fprintf(&b, "| %s | %s |\n", HiveSlugField, emptyDash(markdownCell(p.HiveSlug)))
	fmt.Fprintf(&b, "| %s | %s |\n", fleetreport.HiveNameField, emptyDash(markdownCell(fleetreport.NormalizeHiveName(p.HiveName))))
	fmt.Fprintf(&b, "| %s | %s |\n", fleetreport.SpokeField, markdownCell(fleetreport.SpokeLink(fleetreport.NormalizeHiveName(p.HiveName), p.HiveID, fleetreport.NormalizeSpokeURL(p.SpokeURL))))
	fmt.Fprintf(&b, "| %s | %s |\n", ProjectOrgField, emptyDash(markdownCell(p.ProjectOrg)))
	fmt.Fprintf(&b, "| %s | L%d |\n", ACMMLevelField, p.ACMMLevel)
	fmt.Fprintf(&b, "| %s | %s (%s) |\n", HiveVersionField, emptyDash(markdownCell(p.Version)), emptyDash(markdownCell(p.Commit)))
	fmt.Fprintf(&b, "| %s | %s |\n", ClusterIDField, emptyDash(markdownCell(p.ClusterID)))

	b.WriteString("\n### Failing signal\n\n| Field | Value |\n|---|---|\n")
	fmt.Fprintf(&b, "| %s | `%s` |\n", SignalField, safeKeyPart(p.Signal))
	fmt.Fprintf(&b, "| %s | %s |\n", CheckedField, emptyDash(markdownCell(strings.Join(p.Checked, "; "))))
	fmt.Fprintf(&b, "| %s | %s |\n", ReproField, emptyDash(markdownCell(p.Repro)))
	fmt.Fprintf(&b, "| %s | %s |\n", CapturedAtField, capturedAt(p.CapturedAt))

	b.WriteString("\n### Attribution\n\n")
	fmt.Fprintf(&b, "%s ran the hive doctor as a ClankeR (contributor relay) on their own machine, on this hive's behalf.\n", emptyDash(markdownCell(p.Contributor)))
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

// safeKeyPart reduces a value to the alphabet a dedupe key may contain. Any
// other character becomes "-", so a crafted hive id or signal cannot inject
// "::", an HTML comment opener, or whitespace into a key or marker.
func safeKeyPart(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// markdownCell makes a free-text value safe inside a Markdown table cell. It
// is used for every field the doctor or its caller supplies: a value carrying
// "|" would break the table, and a value carrying "<" could otherwise plant an
// HTML comment (including a second dedupe marker) that a later search reads.
func markdownCell(s string) string {
	s = redactReportText(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", "\\|")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

// singleLine reduces a title fragment to one line without table escaping.
func singleLine(s string) string {
	s = redactReportText(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// redactedEnvTokens names the environment variables whose literal values are
// scrubbed from a report: the GitHub tokens available to the current relay,
// including legacy tokens without a prefix, and the hive tokens the relay
// exports to its agent. HIVE_REGISTRATION_TOKEN carries one token per hub,
// comma-separated, and none has a shape logscrub recognises.
var redactedEnvTokens = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "HIVE_REGISTRATION_TOKEN", "HIVE_TOKEN"}

// minRedactedTokenLen keeps a stray short value (a placeholder, a single
// character) from blanking ordinary words throughout a report.
const minRedactedTokenLen = 8

// redactReportText scrubs recognized credential shapes and the literal values
// of redactedEnvTokens.
func redactReportText(s string) string {
	for _, name := range redactedEnvTokens {
		for _, value := range strings.Split(os.Getenv(name), ",") {
			if value = strings.TrimSpace(value); len(value) >= minRedactedTokenLen {
				s = strings.ReplaceAll(s, value, "[REDACTED]")
			}
		}
	}
	return logscrub.ScrubString(s)
}
