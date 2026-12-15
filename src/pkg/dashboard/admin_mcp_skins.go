package dashboard

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// admin_mcp_skins.go — the provider side of the admin MCP skins_get tool
// (RFC #22969 S-52). The spoke deliberately serves only manifests over HTTP
// (GET /api/skins/{owner}/{slug}/{version}: metadata and digest, never the
// spec), so the full document an agent needs to inspect, remix or export a
// skin is read here, from the same immutable library the import endpoint
// writes and the same built-ins the binary ships.

// readSkinsGet resolves one skin ref to its full document: a built-in
// hive/<id>[@1.0.0] (or a bare theme id, as ?skin= accepts), or an installed
// owner/slug[@version] from the local library (without a version pin, the
// highest stored version wins, as the library resolves it).
func (p dashboardAdminMCPProvider) readSkinsGet(args map[string]any) (any, error) {
	if p.server == nil {
		return nil, fmt.Errorf("%w: dashboard server unavailable", adminmcp.ErrForbidden)
	}
	ref := strings.TrimSpace(adminMCPStringArg(args, "skin"))
	if ref == "" {
		return nil, fmt.Errorf("skin is required: hive/<id> or owner/slug[@version]")
	}
	source := "installed"
	var sk skin.Skin
	if built, ok := skin.Builtin(ref); ok {
		sk, source = built, "built-in"
	} else {
		found, ok, err := p.server.skins().Get(ref)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("unknown skin %s", ref)
		}
		sk = found
	}
	if sk.Digest == "" {
		digest, err := skin.Digest(&sk)
		if err != nil {
			return nil, err
		}
		sk.Digest = digest
	}
	// The canonical JSON is the export form: the exact bytes the digest is
	// computed over, so a saved file re-validates unchanged.
	document, err := skin.Canonical(&sk)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id":       sk.Metadata.ID,
		"version":  sk.Metadata.Version,
		"name":     sk.Metadata.Name,
		"digest":   sk.Digest,
		"source":   source,
		"document": json.RawMessage(document),
	}, nil
}
