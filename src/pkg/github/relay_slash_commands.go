package github

import "github.com/hivecommons/hive/pkg/prosefilter"

// NeutralizeSlashCommands escapes every command-shaped line (`/lgtm`,
// `/approve`, `/hold`, `/retest`, `/hive decision`, ...) in an agent-authored
// body the relays post under the hive's own account, so neither Prow nor the
// hive's dashboard-approval parser (ParsePRApprovalCommandComment) obeys it.
// The rule lives in the crux prosefilter so the egress proxy applies the very
// same escape to an agent's own `gh` writes (hivecommons/hive#20584).
func NeutralizeSlashCommands(body string) string { return prosefilter.NeutralizeSlashCommands(body) }
