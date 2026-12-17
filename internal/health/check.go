package health

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	// certWarnDays is well inside the window in which kcert should have
	// renewed, so reaching it means renewal is broken.
	certWarnDays = 14
	// notReadyAfter is how long a pod may stay unready without a reason
	// Kubernetes itself calls an error (slow pulls, long migrations).
	notReadyAfter = 15 * time.Minute
)

// Problem is one thing that needs a human. Key identifies it across checks,
// so it must not contain anything that changes while it persists.
type Problem struct {
	Key     string `json:"key"`
	Summary string `json:"summary"`
}

// Check inspects the cluster. An error means the check itself could not
// complete, so an empty result must not be read as healthy.
func Check(ctx context.Context, c kubernetes.Interface, now time.Time) ([]Problem, error) {
	var out []Problem
	add := func(key, format string, args ...any) {
		out = append(out, Problem{Key: key, Summary: fmt.Sprintf(format, args...)})
	}

	nodes, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, n := range nodes.Items {
		for _, cond := range n.Status.Conditions {
			switch {
			case cond.Type == corev1.NodeReady && cond.Status != corev1.ConditionTrue:
				add("node/"+n.Name+"/ready", "server %s is not ready: %s", n.Name, cond.Message)
			case (cond.Type == corev1.NodeDiskPressure || cond.Type == corev1.NodeMemoryPressure || cond.Type == corev1.NodePIDPressure) && cond.Status == corev1.ConditionTrue:
				add("node/"+n.Name+"/"+string(cond.Type), "server %s reports %s", n.Name, cond.Type)
			}
		}
	}

	cjs, err := c.BatchV1().CronJobs("").List(ctx, metav1.ListOptions{LabelSelector: "jekyo.io/backup=true"})
	if err != nil {
		return nil, err
	}
	for _, cj := range cjs.Items {
		b := BackupState(cj, now)
		if !b.Overdue {
			continue
		}
		last := "it has never succeeded"
		if !b.LastSuccess.IsZero() {
			last = "last success " + b.LastSuccess.UTC().Format("2006-01-02 15:04 UTC")
		}
		add("backup/"+cj.Namespace+"/"+cj.Name, "backup of %s/%s is overdue: %s", appOf(cj.Namespace), cj.Labels["jekyo.io/volume"], last)
	}

	pods, err := c.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, p := range pods.Items {
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		// keyed by owner: a replacement pod with the same fault is the
		// same problem
		key := "pod/" + p.Namespace + "/" + owner(p)
		if why := PodProblem(p); why != "" {
			add(key, "%s: pod %s: %s", appOf(p.Namespace), p.Name, why)
		} else if since, waiting := notReadySince(p); waiting && now.Sub(since) > notReadyAfter {
			add(key, "%s: pod %s has not been ready since %s", appOf(p.Namespace), p.Name, since.UTC().Format("2006-01-02 15:04 UTC"))
		}
	}

	ings, err := c.NetworkingV1().Ingresses("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, ing := range ings.Items {
		for _, t := range ing.Spec.TLS {
			sec, err := c.CoreV1().Secrets(ing.Namespace).Get(ctx, t.SecretName, metav1.GetOptions{})
			if err != nil {
				continue // not issued yet; kcert retries
			}
			cert := leaf(sec.Data["tls.crt"])
			if cert == nil {
				continue
			}
			days := int(cert.NotAfter.Sub(now).Hours() / 24)
			if days < certWarnDays {
				verb := "expires"
				if cert.NotAfter.Before(now) {
					verb = "expired"
				}
				add("cert/"+ing.Namespace+"/"+t.SecretName, "certificate for %s %s %s", strings.Join(t.Hosts, ", "), verb, cert.NotAfter.UTC().Format("2006-01-02"))
			}
		}
	}
	return dedupe(out), nil
}

func appOf(ns string) string { return strings.TrimPrefix(ns, "jekyo-") }

func owner(p corev1.Pod) string {
	if len(p.OwnerReferences) > 0 {
		o := p.OwnerReferences[0]
		name := o.Name
		// a ReplicaSet or Job name ends in a hash or run number
		if o.Kind == "ReplicaSet" || o.Kind == "Job" {
			if i := strings.LastIndex(name, "-"); i > 0 {
				name = name[:i]
			}
		}
		return name
	}
	return p.Name
}

func notReadySince(p corev1.Pod) (time.Time, bool) {
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady {
			// a job's pod is running, not serving
			if len(p.OwnerReferences) > 0 && p.OwnerReferences[0].Kind == "Job" {
				return time.Time{}, false
			}
			return cond.LastTransitionTime.Time, cond.Status != corev1.ConditionTrue
		}
	}
	// never scheduled far enough to have the condition
	return p.CreationTimestamp.Time, p.Status.Phase == corev1.PodPending
}

func leaf(chain []byte) *x509.Certificate {
	block, _ := pem.Decode(chain)
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return cert
}

// dedupe keeps the first problem per key (replicas share one) in key order.
func dedupe(in []Problem) []Problem {
	seen := map[string]bool{}
	var out []Problem
	for _, p := range in {
		if !seen[p.Key] {
			seen[p.Key] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
