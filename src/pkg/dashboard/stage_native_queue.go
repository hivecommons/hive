package dashboard

import (
	"strings"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// nativeQueuedReason reports a stage reason that says the PR is in GitHub's
// native merge queue (native-merge-queued, with or without its position),
// whoever queued it. The Overview card and the stage tracker's caption and
// actor read it, so it lives outside the card's files.
func nativeQueuedReason(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), stageengineprstage.AutoMergeReasonNativeQueued)
}
