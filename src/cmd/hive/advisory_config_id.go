package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/hivecommons/hive/pkg/config"
)

// advisoryConfigID is a short hex id of the policies and advisory settings
// behind a digest, stamped into the comment footer so two reports can be told
// apart by configuration. Empty when the config cannot be encoded.
func advisoryConfigID(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	raw, err := json.Marshal(struct {
		Policies config.PoliciesConfig
		Advisory any
	}{cfg.Policies, cfg.Governor.Advisory})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:12]
}
