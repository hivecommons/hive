package hub

import (
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/imageref"
	"github.com/hivecommons/hive/pkg/terminalassert"
)

func imageTagIsMutable(image string) bool {
	return imageref.IsMutable(image)
}

func SelfImageReleaseChannel() string { return spoke.SelfImageReleaseChannel() }

func SelfDeploymentImage() string { return spoke.SelfDeploymentImage() }

const (
	ssoClockSkew = 30 * time.Second

	// infoTerminalKey is the domain-separation label for the terminal signing
	// sub-key. Provisioning (provisionTerminalKey) MUST use the SAME label the
	// spoke's self-derive lane uses, or a hub-provisioned key and a
	// self-derived one stop agreeing and terminal assertions fail to verify.
	// This aliases the pkg/terminalassert leaf — the single owner of the
	// terminal-assertion key material (#29168), which the spoke side also
	// delegates to — rather than repeating its value: copying the literal here
	// is exactly what #6719 reported, and a copy keeps the invariant true only
	// by coincidence.
	infoTerminalKey = terminalassert.InfoKey

	// EnvTerminalKey is the env var carrying the per-hive terminal signing key.
	// Aliased from the leaf for the same reason: the hub writes this variable
	// and the spoke reads it, so a divergent spelling would silently deliver
	// the key to a name nothing reads.
	EnvTerminalKey = terminalassert.EnvTerminalKey

	mutableTagSuffix = "-latest"
)
