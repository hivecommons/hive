package hivectl

import (
	"context"
	"regexp"
	"runtime/debug"
)

// Build metadata supplied by the release image build.
var (
	buildVersion string
	buildCommit  string
)

var protocolVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

// VersionReport describes the CLI build and the local relay's self-reported protocol.
type VersionReport struct {
	Schema                     string  `json:"schema" yaml:"schema"`
	HivectlVersion             string  `json:"hivectl_version" yaml:"hivectl_version"`
	Commit                     string  `json:"commit,omitempty" yaml:"commit,omitempty"`
	ContributorProtocolVersion *string `json:"contributor_protocol_version" yaml:"contributor_protocol_version"`
}

// CurrentVersion reads build metadata and the selected local relay status.
// It works independently of the dashboard and hub.
func CurrentVersion(ctx context.Context) VersionReport {
	report := VersionReport{
		Schema:         "hive.version/v1",
		HivectlVersion: buildVersion,
		Commit:         buildCommit,
	}
	if report.Commit == "unknown" {
		report.Commit = ""
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if report.HivectlVersion == "" {
			report.HivectlVersion = info.Main.Version
		}
		if report.Commit == "" {
			for _, setting := range info.Settings {
				if setting.Key == "vcs.revision" {
					report.Commit = setting.Value
					break
				}
			}
		}
	}
	if report.HivectlVersion == "" {
		report.HivectlVersion = "(devel)"
	}
	if store, err := DefaultProfileStore(); err == nil {
		if status, err := store.LoadRelayStatus(); err == nil &&
			protocolVersionPattern.MatchString(status.ContributorProtocolVersion) &&
			store.relayStatusIsLive(ctx, status) {
			report.ContributorProtocolVersion = &status.ContributorProtocolVersion
		}
	}
	return report
}
