package health

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func certPEM(t *testing.T, notAfter time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestCheck(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	ingress := func(name string, notAfter time.Time) []runtime.Object {
		return []runtime.Object{
			&networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "jekyo-shop"},
				Spec: networkingv1.IngressSpec{TLS: []networkingv1.IngressTLS{{Hosts: []string{name + ".com"}, SecretName: name + "-tls"}}}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name + "-tls", Namespace: "jekyo-shop"}, Data: map[string][]byte{"tls.crt": certPEM(t, notAfter)}},
		}
	}
	pod := func(name, kind string, unreadyFor time.Duration) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "jekyo-shop", OwnerReferences: []metav1.OwnerReference{{Kind: kind, Name: "web-abc"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{
				Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-unreadyFor))}}},
		}
	}
	backup := cronJob("0 4 * * *", now.Add(-60*24*time.Hour), nil)
	backup.Name, backup.Namespace = "backup-data", "jekyo-shop"
	backup.Labels = map[string]string{"jekyo.io/backup": "true", "jekyo.io/volume": "data"}

	objs := []runtime.Object{
		&backup,
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue}, {Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue}}}},
		pod("web-abc-1", "ReplicaSet", time.Hour),
		pod("web-abc-2", "ReplicaSet", time.Hour), // same owner: one problem
		pod("starting", "StatefulSet", time.Minute),
		pod("job", "Job", 5*time.Hour),
	}
	objs = append(objs, ingress("old", now.Add(5*24*time.Hour))...)
	objs = append(objs, ingress("fine", now.Add(60*24*time.Hour))...)

	got, err := Check(context.Background(), fake.NewSimpleClientset(objs...), now)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, p := range got {
		keys = append(keys, p.Key)
	}
	want := "backup/jekyo-shop/backup-data cert/jekyo-shop/old-tls node/n1/DiskPressure pod/jekyo-shop/web"
	if strings.Join(keys, " ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(keys, " "), want)
	}
}
