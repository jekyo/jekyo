package main

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/jekyo/jekyo/internal/compile"
	"github.com/jekyo/jekyo/internal/deploy"
	"github.com/jekyo/jekyo/internal/kube"
)

func TestUsedImages(t *testing.T) {
	const reg = "registry.jekyo.local/shop/"
	labels := map[string]string{compile.LabelApp: "shop"}
	c := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "jekyo-shop", Labels: labels}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hand-made", Namespace: "default"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Image: reg + "tool"}}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "jekyo-release-v1", Namespace: "jekyo-shop",
			Labels: map[string]string{compile.LabelApp: "shop", "jekyo.io/release": "1"}},
			Data: map[string][]byte{"manifest.yaml": []byte("image: " + reg + "web:aaa\ninitContainers:\n- image: \"" + reg + "web-side:bbb\"\n")}},
	)
	used, err := usedImages(context.Background(), &deploy.Deployer{Client: &kube.Client{Typed: c}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		repo, tag string
		want      bool
	}{
		{"shop/web", "aaa", true}, {"shop/web-side", "bbb", true}, {"shop/tool", "latest", true},
		{"shop/web", "bbb", false}, {"shop/web", "aa", false}, {"shop/tool", "v1", false},
	} {
		if got := imageUsed(used, tc.repo, tc.tag, "sha256:x"); got != tc.want {
			t.Errorf("%s:%s used = %v", tc.repo, tc.tag, got)
		}
	}
}
