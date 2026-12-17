package health

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func cronJob(schedule string, created time.Time, success *time.Time) batchv1.CronJob {
	cj := batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(created)},
		Spec:       batchv1.CronJobSpec{Schedule: schedule},
	}
	if success != nil {
		t := metav1.NewTime(*success)
		cj.Status.LastSuccessfulTime = &t
	}
	return cj
}

func TestBackupState(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC) // a Thursday
	at := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	old := now.Add(-60 * 24 * time.Hour)
	cases := []struct {
		name     string
		schedule string
		created  time.Time
		success  *time.Time
		overdue  bool
	}{
		{"daily, ran tonight", "0 3 * * *", old, at(6 * time.Hour), false},
		{"daily, one miss tolerated", "0 3 * * *", old, at(30 * time.Hour), false},
		{"daily, two misses", "0 3 * * *", old, at(54 * time.Hour), true},
		{"weekly, four days old", "0 4 * * 0", old, at(4*24*time.Hour + 5*time.Hour), false},
		{"weekly, three weeks old", "0 4 * * 0", old, at(21 * 24 * time.Hour), true},
		{"never succeeded for 60 days", "0 4 * * *", old, nil, true},
		{"just created", "0 4 * * *", now.Add(-time.Hour), nil, false},
		{"unparseable schedule", "nonsense", old, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := BackupState(cronJob(tc.schedule, tc.created, tc.success), now).Overdue; got != tc.overdue {
				t.Errorf("overdue = %v, want %v", got, tc.overdue)
			}
		})
	}
	suspended := cronJob("0 4 * * *", old, nil)
	yes := true
	suspended.Spec.Suspend = &yes
	if b := BackupState(suspended, now); b.Overdue || !b.Suspended {
		t.Errorf("suspended: %+v", b)
	}
}

func TestPodProblem(t *testing.T) {
	waiting := func(reason, msg string) corev1.Pod {
		return corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			RestartCount: 7, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: msg}}}}}}
	}
	for _, tc := range []struct {
		pod  corev1.Pod
		want string
	}{
		{waiting("ContainerCreating", ""), ""},
		{waiting("CrashLoopBackOff", "back-off 5m0s"), "CrashLoopBackOff (7 restarts)"},
		{waiting("CreateContainerConfigError", `secret "x" not found`), `CreateContainerConfigError: secret "x" not found`},
		{corev1.Pod{}, ""},
	} {
		if got := PodProblem(tc.pod); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
