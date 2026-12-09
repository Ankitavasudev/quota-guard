//go:build integration

package controller

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	appsv1alpha1 "github.com/Ankitavasudev/quota-guard/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// TestReconcileAgainstARealAPIServer runs the reconciler against etcd and
// kube-apiserver instead of the fake client: the CRD is installed for real, the
// status subresource is enforced, and the status update has to be accepted.
//
// It needs the envtest binaries. `make test-envtest` downloads them and sets
// KUBEBUILDER_ASSETS; without that variable the test skips.
func TestReconcileAgainstARealAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run `make test-envtest`")
	}

	ctrl.SetLogger(zap.New(zap.WriteTo(io.Discard), zap.UseDevMode(true)))

	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatalf("start envtest: %v", err)
	}
	t.Cleanup(func() {
		// envtest cannot signal child processes on Windows ("not supported by
		// windows"); Linux and macOS CI still fail on a bad shutdown.
		if err := testEnv.Stop(); err != nil && goruntime.GOOS != "windows" {
			t.Errorf("stop envtest: %v", err)
		}
	})

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(appsv1alpha1.AddToScheme(scheme))

	cli, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	ctx := context.Background()
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "envtest-quota"}}
	if err := cli.Create(ctx, namespace); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	budget := &appsv1alpha1.ResourceBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: "main"},
		Spec:       appsv1alpha1.ResourceBudgetSpec{CPU: "1", Memory: "1Gi"},
	}
	if err := cli.Create(ctx, budget); err != nil {
		t.Fatalf("create ResourceBudget: %v", err)
	}

	for name, millicores := range map[string]int64{"api-a": 1000, "api-b": 600} {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: name},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:  "app",
					Image: "registry.k8s.io/pause:3.10",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse(fmt.Sprintf("%dm", millicores)),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
					},
				}},
			},
		}
		if err := cli.Create(ctx, pod); err != nil {
			t.Fatalf("create pod %s: %v", name, err)
		}
	}

	reconciler := &ResourceBudgetReconciler{
		Client:   cli,
		Scheme:   scheme,
		Recorder: record.NewFakeRecorder(10),
	}
	key := types.NamespacedName{Namespace: namespace.Name, Name: budget.Name}
	if _, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key}); err != nil {
		t.Fatalf("reconcile over budget: %v", err)
	}

	updated := &appsv1alpha1.ResourceBudget{}
	if err := cli.Get(ctx, key, updated); err != nil {
		t.Fatalf("get ResourceBudget: %v", err)
	}
	if updated.Status.WithinBudget {
		t.Fatalf("1600m of requests must exceed the 1-core budget: %+v", updated.Status)
	}
	if updated.Status.Pods != 2 {
		t.Fatalf("expected 2 counted pods, got %d", updated.Status.Pods)
	}
	if updated.Status.ObservedCPU != "1600m" {
		t.Fatalf("expected observed CPU 1600m, got %q", updated.Status.ObservedCPU)
	}
	if updated.Status.ObservedMemory != "2Gi" {
		t.Fatalf("expected observed memory 2Gi, got %q", updated.Status.ObservedMemory)
	}

	// Drop the pod that tips the namespace over and reconcile again: the CRD
	// status subresource has to accept the flip back to WithinBudget=true.
	if err := cli.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace.Name, Name: "api-a"}}); err != nil {
		t.Fatalf("delete pod: %v", err)
	}
	if _, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: key}); err != nil {
		t.Fatalf("reconcile within budget: %v", err)
	}
	if err := cli.Get(ctx, key, updated); err != nil {
		t.Fatalf("get ResourceBudget: %v", err)
	}
	if !updated.Status.WithinBudget {
		t.Fatalf("600m of requests should fit in a 1-core budget: %+v", updated.Status)
	}
	if updated.Status.Pods != 1 || updated.Status.ObservedCPU != "600m" {
		t.Fatalf("expected 1 pod at 600m, got %d pods at %q", updated.Status.Pods, updated.Status.ObservedCPU)
	}
}
