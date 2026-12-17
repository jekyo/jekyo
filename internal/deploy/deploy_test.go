package deploy

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/jekyo/jekyo/internal/compile"
	"github.com/jekyo/jekyo/internal/kube"
)

const shop = "jekyo-shop"

// testCluster is an in-memory cluster. Releases and the backup target go
// through the typed client, everything else through the dynamic one; both
// are separate stores here, so tests look at the one the code writes to.
func testCluster(t *testing.T, typed, dynamic []runtime.Object) *Deployer {
	t.Helper()
	lists := map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "persistentvolumeclaims"}: "PersistentVolumeClaimList",
	}
	for _, gvr := range kube.PrunableGVRs() {
		lists[gvr] = gvr.Resource + "List"
	}
	var seed []runtime.Object
	for _, o := range dynamic {
		u, err := toUnstructured(o)
		if err != nil {
			t.Fatal(err)
		}
		seed = append(seed, u)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, seed...)
	// the fake cannot do server-side apply; create-or-replace is enough
	dyn.PrependReactor("patch", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		p := a.(k8stesting.PatchAction)
		if p.GetPatchType() != types.ApplyPatchType {
			return false, nil, nil
		}
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(p.GetPatch()); err != nil {
			return true, nil, err
		}
		err := dyn.Tracker().Create(p.GetResource(), u, p.GetNamespace())
		if errors.IsAlreadyExists(err) {
			err = dyn.Tracker().Update(p.GetResource(), u, p.GetNamespace())
		}
		return true, u, err
	})
	return &Deployer{Client: &kube.Client{Typed: fake.NewSimpleClientset(typed...), Dynamic: dyn}}
}

func configMap(name, app string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: compile.NamespaceFor(app), Labels: map[string]string{compile.LabelApp: app}},
	}
}

func labeledSecret(name string, extra map[string]string) *corev1.Secret {
	l := map[string]string{compile.LabelApp: "shop"}
	for k, v := range extra {
		l[k] = v
	}
	return &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: shop, Labels: l},
	}
}

func names(t *testing.T, d *Deployer, resource, ns string) string {
	t.Helper()
	l, err := d.Client.Dynamic.Resource(schema.GroupVersionResource{Version: "v1", Resource: resource}).Namespace(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, i := range l.Items {
		out = append(out, i.GetName())
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestApplyPrunesOnlyWhatTheAppDropped(t *testing.T) {
	foreign := configMap("foreign", "shop")
	foreign.Labels = nil // someone's own object in the app's namespace
	d := testCluster(t, nil, []runtime.Object{
		configMap("removed", "shop"), foreign, configMap("theirs", "blog"),
		labeledSecret("stale", nil),
		labeledSecret("jekyo-release-v1", map[string]string{releaseLabel: "1"}),
		labeledSecret(compile.BackupSecretName, nil),
		&corev1.PersistentVolumeClaim{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
			ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: shop, Labels: map[string]string{compile.LabelApp: "shop"}}},
	})
	rev, err := d.Apply(context.Background(), "shop", []runtime.Object{configMap("kept", "shop")})
	if err != nil || rev != 1 {
		t.Fatalf("revision %d: %v", rev, err)
	}
	if got := names(t, d, "configmaps", shop); got != "foreign kept" {
		t.Errorf("configmaps: %s", got)
	}
	if got := names(t, d, "configmaps", "jekyo-blog"); got != "theirs" {
		t.Errorf("another app was touched: %s", got)
	}
	if got := names(t, d, "secrets", shop); got != "jekyo-backup jekyo-release-v1" {
		t.Errorf("secrets: %s", got)
	}
	if got := names(t, d, "persistentvolumeclaims", shop); got != "data" {
		t.Errorf("a volume no longer rendered must survive: %q", got)
	}
}

func TestApplyFailureKeepsWhatRuns(t *testing.T) {
	d := testCluster(t, nil, []runtime.Object{configMap("running", "shop")})
	d.Client.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("the API said no")
	})
	if _, err := d.Apply(context.Background(), "shop", []runtime.Object{configMap("new", "shop")}); err == nil || !strings.Contains(err.Error(), "the API said no") {
		t.Fatalf("got %v", err)
	}
	if got := names(t, d, "configmaps", shop); got != "running" {
		t.Errorf("a failed deploy pruned: %q", got)
	}
	if revs, _ := d.Releases(context.Background(), "shop"); len(revs) != 0 {
		t.Errorf("a failed deploy was recorded: %v", revs)
	}
}

func TestApplyRefusesAnotherAppsDomain(t *testing.T) {
	ing := func(app string) *networkingv1.Ingress {
		return &networkingv1.Ingress{
			TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: compile.NamespaceFor(app), Labels: map[string]string{compile.LabelApp: app}},
			Spec:       networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: "example.com"}}},
		}
	}
	d := testCluster(t, []runtime.Object{ing("blog")}, []runtime.Object{ing("blog")})
	if _, err := d.Apply(context.Background(), "shop", []runtime.Object{configMap("c", "shop"), ing("shop")}); err == nil || !strings.Contains(err.Error(), "example.com") {
		t.Fatalf("got %v", err)
	}
	if got := names(t, d, "configmaps", shop); got != "" {
		t.Errorf("applied before the conflict was found: %s", got)
	}
}

func TestReleasesKeepTheLastTen(t *testing.T) {
	ctx := context.Background()
	d := testCluster(t, nil, nil)
	for i := 1; i <= 12; i++ {
		if rev, err := d.Apply(ctx, "shop", []runtime.Object{configMap(fmt.Sprintf("c%d", i), "shop")}); err != nil || rev != i {
			t.Fatalf("deploy %d: revision %d, %v", i, rev, err)
		}
	}
	revs, err := d.Releases(ctx, "shop")
	if err != nil || len(revs) != 10 || revs[0].Revision != 3 || revs[9].Revision != 12 {
		t.Fatalf("%d releases, %v", len(revs), err)
	}
	// rolling back re-applies the old objects and drops the newer ones
	rev, err := d.ApplyManifest(ctx, "shop", revs[2].Manifest)
	if err != nil || rev != 13 {
		t.Fatalf("rollback: revision %d, %v", rev, err)
	}
	if got := names(t, d, "configmaps", shop); got != "c5" {
		t.Errorf("after rollback to v5: %s", got)
	}
	if _, err := d.ApplyManifest(ctx, "shop", []byte("\n---\n")); err == nil {
		t.Error("an empty manifest would prune the whole app")
	}
}

func TestDown(t *testing.T) {
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: shop}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: shop}}
	for _, tc := range []struct {
		name            string
		typed           []runtime.Object
		withVolumes     bool
		kept, nsRemoved bool
	}{
		{"volumes protect the namespace", []runtime.Object{ns, pvc}, false, true, false},
		{"nothing to keep", []runtime.Object{ns}, false, false, true},
		{"volumes asked for too", []runtime.Object{ns, pvc}, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testCluster(t, tc.typed, []runtime.Object{configMap("c", "shop")})
			kept, err := d.Down(ctx, "shop", tc.withVolumes)
			if err != nil || kept != tc.kept {
				t.Fatalf("kept %v, %v", kept, err)
			}
			_, err = d.Client.Typed.CoreV1().Namespaces().Get(ctx, shop, metav1.GetOptions{})
			if errors.IsNotFound(err) != tc.nsRemoved {
				t.Errorf("namespace: %v", err)
			}
		})
	}
	if _, err := testCluster(t, nil, nil).Down(ctx, "shop", true); err == nil {
		t.Error("deleting an app that does not exist must say so")
	}
}

func TestSyncBackupTarget(t *testing.T) {
	ctx := context.Background()
	yes := true
	backup := func(app, name string, annotation string) *batchv1.CronJob {
		cj := &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: compile.NamespaceFor(app),
				Labels: map[string]string{compile.LabelApp: app, "jekyo.io/backup": "true"}},
			Spec: batchv1.CronJobSpec{Suspend: &yes},
		}
		if annotation != "" {
			cj.Annotations = map[string]string{compile.BackupSuspendedAnnotation: annotation}
		}
		return cj
	}
	d := testCluster(t, []runtime.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: compile.BackupSecretName, Namespace: "kube-system"}, Data: map[string][]byte{"repo-base": []byte("new")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: compile.BackupSecretName, Namespace: shop}, Data: map[string][]byte{"repo-base": []byte("old")}},
		backup("shop", "waiting", "no backup target"),
		backup("shop", "paused-by-hand", ""),
		backup("blog", "waiting", "no backup target"),
	}, nil)
	apps, err := d.SyncBackupTarget(ctx)
	if err != nil || strings.Join(apps, " ") != "blog shop" {
		t.Fatalf("%v %v", apps, err)
	}
	for _, ns := range []string{shop, "jekyo-blog"} {
		sec, err := d.Client.Typed.CoreV1().Secrets(ns).Get(ctx, compile.BackupSecretName, metav1.GetOptions{})
		if err != nil || string(sec.Data["repo-base"]) != "new" {
			t.Errorf("%s: secret %v %v", ns, sec, err)
		}
	}
	suspended := func(name string) bool {
		cj, err := d.Client.Typed.BatchV1().CronJobs(shop).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return *cj.Spec.Suspend
	}
	if suspended("waiting") || !suspended("paused-by-hand") {
		t.Error("must resume exactly what jekyo suspended")
	}
}
