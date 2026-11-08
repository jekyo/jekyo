package main

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/jekyo/jekyo/internal/compile"
	"github.com/jekyo/jekyo/internal/deploy"
	"github.com/jekyo/jekyo/internal/kube"
)

// restartPod builds a pod carrying the app/service labels doRestart selects on.
func restartPod(name, app, svc string, phase corev1.PodPhase, ready bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: compile.NamespaceFor(app),
			Labels: map[string]string{
				compile.LabelApp:     app,
				compile.LabelService: svc,
			},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
	cond := corev1.ConditionFalse
	if ready {
		cond = corev1.ConditionTrue
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: cond}}
	return p
}

func statefulSet(name, app, svc string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: compile.NamespaceFor(app),
			Labels: map[string]string{
				compile.LabelApp:     app,
				compile.LabelService: svc,
			},
		},
	}
}

// A crash-looping StatefulSet pod is never replaced by the rolling update,
// so restart must delete it rather than only bump the template annotation
// (issue #40).
func TestRestartDeletesNotReadyPod(t *testing.T) {
	c := fake.NewSimpleClientset(
		statefulSet("postgres", "shop", "postgres"),
		restartPod("postgres-0", "shop", "postgres", corev1.PodRunning, false),
	)
	d := &deploy.Deployer{Client: &kube.Client{Typed: c}}

	if err := doRestart(context.Background(), d, "shop", "postgres"); err != nil {
		t.Fatalf("doRestart: %v", err)
	}

	ns := compile.NamespaceFor("shop")
	if _, err := c.CoreV1().Pods(ns).Get(context.Background(), "postgres-0", metav1.GetOptions{}); err == nil {
		t.Fatal("stuck pod postgres-0 still exists: the rolling update will never replace it")
	}
	sts, err := c.AppsV1().StatefulSets(ns).Get(context.Background(), "postgres", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get statefulset: %v", err)
	}
	if sts.Spec.Template.Annotations["jekyo.io/restarted-at"] == "" {
		t.Error("restarted-at annotation not set")
	}
}

// A healthy pod is left to the controller, so a multi-replica StatefulSet
// still rolls one pod at a time instead of losing every replica at once.
func TestRestartKeepsReadyPods(t *testing.T) {
	c := fake.NewSimpleClientset(
		statefulSet("web", "shop", "web"),
		restartPod("web-0", "shop", "web", corev1.PodRunning, true),
		restartPod("web-1", "shop", "web", corev1.PodRunning, true),
	)
	d := &deploy.Deployer{Client: &kube.Client{Typed: c}}

	if err := doRestart(context.Background(), d, "shop", "web"); err != nil {
		t.Fatalf("doRestart: %v", err)
	}
	pods, err := c.CoreV1().Pods(compile.NamespaceFor("shop")).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list pods: %v", err)
	}
	if len(pods.Items) != 2 {
		t.Fatalf("ready pods deleted: %d of 2 left", len(pods.Items))
	}
}

// CronJob pods share the app label. A finished backup run is not stuck, and
// deleting it would throw away run history.
func TestRestartSkipsCompletedAndTerminatingPods(t *testing.T) {
	now := metav1.NewTime(time.Now())
	terminating := restartPod("web-0", "shop", "web", corev1.PodRunning, false)
	terminating.DeletionTimestamp = &now
	terminating.Finalizers = []string{"kubernetes"}

	c := fake.NewSimpleClientset(
		statefulSet("web", "shop", "web"),
		restartPod("backup-data-1", "shop", "web", corev1.PodSucceeded, false),
		restartPod("failed-run", "shop", "web", corev1.PodFailed, false),
		terminating,
	)
	d := &deploy.Deployer{Client: &kube.Client{Typed: c}}

	if err := doRestart(context.Background(), d, "shop", "web"); err != nil {
		t.Fatalf("doRestart: %v", err)
	}
	for _, name := range []string{"backup-data-1", "failed-run", "web-0"} {
		if _, err := c.CoreV1().Pods(compile.NamespaceFor("shop")).Get(context.Background(), name, metav1.GetOptions{}); err != nil {
			t.Errorf("%s was deleted: %v", name, err)
		}
	}
}

// Nothing to restart stays an error, and no pod is touched on the way out.
func TestRestartWithNoWorkloads(t *testing.T) {
	c := fake.NewSimpleClientset(restartPod("orphan-0", "shop", "web", corev1.PodRunning, false))
	d := &deploy.Deployer{Client: &kube.Client{Typed: c}}

	if err := doRestart(context.Background(), d, "shop", "web"); err == nil {
		t.Fatal("expected an error when there is no workload to restart")
	}
	if _, err := c.CoreV1().Pods(compile.NamespaceFor("shop")).Get(context.Background(), "orphan-0", metav1.GetOptions{}); err != nil {
		t.Errorf("orphan-0 deleted despite the restart failing: %v", err)
	}
}
