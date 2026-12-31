package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/governor"
)

// Repo card row helpers, split out of status_builder.go, which is over its
// file-size ratchet baseline (hivecommons/hive#20019) and cannot grow.

func repoRowKey(rows map[string]string, repo string) string {
	if key, ok := rows[repo]; ok {
		return key
	}
	return repo
}

func repoMode(govState governor.State, repoName, full string) string {
	if len(govState.RepoModes) == 0 {
		return ""
	}
	for _, key := range []string{repoName, full} {
		if mode, ok := govState.RepoModes[key]; ok {
			return strings.ToLower(string(mode))
		}
	}
	return ""
}
