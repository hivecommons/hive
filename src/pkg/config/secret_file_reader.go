package config

import (
	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/keystore"
)

// Every key file crux/config reads goes through a reader the process installs,
// and crux/config refuses the read when there is none (hivecommons/crux#554).
// crux/agent installs one, but hive-admin-mcp, hive-doctor-file and
// hive-quota-publisher do not link that package. Every hive binary that
// resolves a key links this one, so it installs the same reader.
func init() {
	cruxconfig.SetSecretFileReader(keystore.ReadFile)
}
