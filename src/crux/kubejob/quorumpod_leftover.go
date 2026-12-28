package kubejob

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// RemoveLeftoverQuorumJobs deletes the Quorum Jobs nothing manages and
// returns their names (#27251). The orphan sweep skips Quorum Jobs, and a
// leftover pod holds the Discord token. It is for a boot with pod mode off:
// beside StartQuorumPod it would delete the Job that start just made. It
// deletes this process's Jobs (a container restart keeps the pod's name and
// uid) and those of managers that are gone. A live other manager keeps its
// Job: during a surge rollout that process is still serving. Outside a
// cluster, and without the list verb on jobs, there is nothing to remove.
func (l *Launcher) RemoveLeftoverQuorumJobs(ctx context.Context) ([]string, error) {
	ns, err := l.namespace()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	jobs, err := l.listQuorumJobs(ctx, ns)
	if err != nil && strings.Contains(err.Error(), "HTTP 403") {
		return nil, nil
	}
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	name, err := l.podName()
	if err != nil {
		return nil, fmt.Errorf("kubejob: telling hive's own quorum jobs from another's: %w", err)
	}
	pod, err := l.selfPod(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("kubejob: reading hive's own pod to tell its quorum jobs from another's: %w", err)
	}
	self := name + "/" + pod.Metadata.UID
	var removed []string
	var errs []error
	for _, job := range jobs {
		if job.manager != self && !l.quorumManagerGone(ctx, ns, job.manager) {
			continue
		}
		switch err := l.delete(ctx, quorumJobPath(ns, job.name)); {
		case err == nil:
			removed = append(removed, job.name)
		case !isNotFound(err):
			errs = append(errs, fmt.Errorf("kubejob: deleting the leftover quorum job %s: %w", job.name, err))
		}
	}
	return removed, errors.Join(errs...)
}
