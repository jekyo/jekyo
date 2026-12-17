// Package health decides what is wrong with a JEKYO cluster. `jekyo status`,
// `jekyo top` and `jekyo alerts` share it so they never disagree.
package health

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// backupSlack is how long past its due time a scheduled run may take before
// it counts as missed.
const backupSlack = time.Hour

// Backup is the state of one scheduled backup.
type Backup struct {
	Suspended   bool
	LastSuccess time.Time // zero = never
	Overdue     bool
}

// BackupState judges a backup CronJob by its last success, not its last
// run: a run that started and never finished is not a backup. One missed
// run is tolerated, two are overdue.
func BackupState(cj batchv1.CronJob, now time.Time) Backup {
	b := Backup{Suspended: cj.Spec.Suspend != nil && *cj.Spec.Suspend}
	since := cj.CreationTimestamp.Time
	if t := cj.Status.LastSuccessfulTime; t != nil {
		b.LastSuccess = t.Time
		since = t.Time
	}
	if b.Suspended {
		return b
	}
	sched, err := cron.ParseStandard(cj.Spec.Schedule)
	if err != nil {
		return b
	}
	// k3s schedules in UTC
	due := sched.Next(sched.Next(since.UTC()))
	if due.IsZero() {
		return b // a schedule that never fires again
	}
	b.Overdue = now.After(due.Add(backupSlack))
	return b
}

// waitingProblems are container waiting reasons that do not resolve by
// waiting a little longer.
var waitingProblems = map[string]bool{
	"CrashLoopBackOff":           true,
	"ImagePullBackOff":           true,
	"ErrImagePull":               true,
	"InvalidImageName":           true,
	"CreateContainerConfigError": true,
	"CreateContainerError":       true,
}

// PodProblem explains why a pod cannot run, or returns "".
func PodProblem(p corev1.Pod) string {
	all := append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
	for _, cs := range all {
		w := cs.State.Waiting
		if w == nil || !waitingProblems[w.Reason] {
			continue
		}
		out := w.Reason
		if w.Reason == "CrashLoopBackOff" {
			return fmt.Sprintf("%s (%d restarts)", out, cs.RestartCount)
		}
		if msg := strings.TrimSpace(w.Message); msg != "" {
			out += ": " + msg
		}
		return out
	}
	return ""
}
