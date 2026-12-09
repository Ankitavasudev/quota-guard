package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	appsv1alpha1 "github.com/Ankitavasudev/quota-guard/api/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatalf("clientgo scheme: %v", err)
	}
	if err := appsv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("quota-guard scheme: %v", err)
	}
	return s
}

func newBudget(namespace, name, cpu, memory string) *appsv1alpha1.ResourceBudget {
	return &appsv1alpha1.ResourceBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       appsv1alpha1.ResourceBudgetSpec{CPU: cpu, Memory: memory},
	}
}

func podWithRequests(namespace, name string, cpuM, memMi int64) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "app",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse(fmt.Sprintf("%dm", cpuM)),
							corev1.ResourceMemory: resource.MustParse(fmt.Sprintf("%dMi", memMi)),
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func reconcileOnce(t *testing.T, b *appsv1alpha1.ResourceBudget, pods []corev1.Pod) appsv1alpha1.ResourceBudgetStatus {
	t.Helper()
	s := testScheme(t)

	builder := fake.NewClientBuilder().WithScheme(s).WithObjects(b).WithStatusSubresource(b)
	for i := range pods {
		builder = builder.WithObjects(&pods[i])
	}
	cli := builder.Build()

	r := &ResourceBudgetReconciler{Client: cli, Scheme: s, Recorder: record.NewFakeRecorder(10)}
	_, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Namespace: b.Namespace, Name: b.Name},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	got := &appsv1alpha1.ResourceBudget{}
	nn := types.NamespacedName{Namespace: b.Namespace, Name: b.Name}
	if err := cli.Get(context.Background(), nn, got); err != nil {
		t.Fatalf("get budget: %v", err)
	}
	return got.Status
}

func TestWithinBudgetWhenPodsFit(t *testing.T) {
	b := newBudget("web", "main", "4", "8Gi")
	pods := []corev1.Pod{
		podWithRequests("web", "a", 2000, 2048),
		podWithRequests("web", "b", 1000, 1024),
	}
	status := reconcileOnce(t, b, pods)
	if !status.WithinBudget {
		t.Fatalf("expected WithinBudget=true, got %+v", status)
	}
	if cond := apimeta.FindStatusCondition(status.Conditions, "WithinBudget"); cond == nil || cond.Status != "True" {
		t.Fatalf("expected WithinBudget condition True, got %+v", cond)
	}
	if status.Pods != 2 {
		t.Fatalf("expected 2 pods counted, got %d", status.Pods)
	}
}

func TestOverBudgetWhenPodsExceed(t *testing.T) {
	b := newBudget("web", "main", "1", "1Gi")
	pods := []corev1.Pod{
		podWithRequests("web", "a", 1500, 2048),
	}
	status := reconcileOnce(t, b, pods)
	if status.WithinBudget {
		t.Fatalf("expected WithinBudget=false, got %+v", status)
	}
	if cond := apimeta.FindStatusCondition(status.Conditions, "WithinBudget"); cond == nil || cond.Status != "False" {
		t.Fatalf("expected WithinBudget condition False, got %+v", cond)
	}
	if cond := apimeta.FindStatusCondition(status.Conditions, "WithinBudget"); cond != nil && cond.Reason != "OverBudget" {
		t.Fatalf("expected reason OverBudget, got %q", cond.Reason)
	}
}

func TestPodsInOtherNamespaceDoNotCount(t *testing.T) {
	b := newBudget("web", "main", "1", "1Gi")
	pods := []corev1.Pod{
		podWithRequests("other", "x", 8000, 8000),
	}
	status := reconcileOnce(t, b, pods)
	if !status.WithinBudget {
		t.Fatalf("expected within budget when pods live elsewhere, got %+v", status)
	}
}

func TestSucceededPodsDoNotCount(t *testing.T) {
	b := newBudget("web", "main", "100m", "64Mi")
	done := podWithRequests("web", "done", 10_000, 10_000)
	done.Status.Phase = corev1.PodSucceeded
	status := reconcileOnce(t, b, []corev1.Pod{done})
	if !status.WithinBudget {
		t.Fatalf("expected succeeded pod not to count, got %+v", status)
	}
}

func TestSucceededPodsAreExcludedFromThePodCount(t *testing.T) {
	b := newBudget("web", "main", "100m", "64Mi")
	done := podWithRequests("web", "done", 10_000, 10_000)
	done.Status.Phase = corev1.PodSucceeded
	failed := podWithRequests("web", "failed", 10_000, 10_000)
	failed.Status.Phase = corev1.PodFailed
	running := podWithRequests("web", "running", 10, 8)

	status := reconcileOnce(t, b, []corev1.Pod{done, failed, running})
	if status.Pods != 1 {
		t.Fatalf("expected only the running pod to be counted, got %d", status.Pods)
	}
}

func TestMetricsAreServedByTheManagerRegistry(t *testing.T) {
	// The manager serves controller-runtime's registry, not prometheus's default
	// one. If these gauges are registered anywhere else, /metrics stays empty.
	const ns = "registry-check"
	cpuRequestGauge.WithLabelValues(ns).Set(0)
	cpuBudgetGauge.WithLabelValues(ns).Set(0)
	memoryRequestGauge.WithLabelValues(ns).Set(0)
	memoryBudgetGauge.WithLabelValues(ns).Set(0)
	storageRequestGauge.WithLabelValues(ns).Set(0)
	ephemeralRequestGauge.WithLabelValues(ns).Set(0)
	overBudgetGauge.WithLabelValues(ns).Set(0)

	families, err := ctrlmetrics.Registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	present := map[string]bool{}
	for _, family := range families {
		present[family.GetName()] = true
	}
	for _, name := range []string{
		"quota_guard_cpu_request_millicores",
		"quota_guard_cpu_budget_millicores",
		"quota_guard_memory_request_bytes",
		"quota_guard_memory_budget_bytes",
		"quota_guard_storage_request_bytes",
		"quota_guard_ephemeral_storage_request_bytes",
		"quota_guard_over_budget",
	} {
		if !present[name] {
			t.Errorf("%s is not in controller-runtime's metrics registry", name)
		}
	}
}

func TestOverBudgetMetricTracksTheReconcileResult(t *testing.T) {
	const ns = "metric-tracking"
	b := newBudget(ns, "main", "1", "1Gi")
	reconcileOnce(t, b, []corev1.Pod{podWithRequests(ns, "a", 1500, 512)})

	value, ok := gaugeValue(t, "quota_guard_over_budget", ns)
	if !ok {
		t.Fatalf("quota_guard_over_budget has no sample for namespace %q", ns)
	}
	if value != 1 {
		t.Fatalf("expected over-budget gauge to be 1, got %v", value)
	}
}

func TestBudgetGaugesExposeTheDeclaredBudget(t *testing.T) {
	const ns = "budget-metric"
	b := newBudget(ns, "main", "2500m", "3Gi")
	reconcileOnce(t, b, nil)

	if value, ok := gaugeValue(t, "quota_guard_cpu_budget_millicores", ns); !ok || value != 2500 {
		t.Fatalf("expected cpu budget gauge 2500, got %v (present=%v)", value, ok)
	}
	if value, ok := gaugeValue(t, "quota_guard_memory_budget_bytes", ns); !ok || value != 3*1024*1024*1024 {
		t.Fatalf("expected memory budget gauge 3Gi, got %v (present=%v)", value, ok)
	}
}

func gaugeValue(t *testing.T, metricName, namespace string) (float64, bool) {
	t.Helper()
	families, err := ctrlmetrics.Registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() != metricName {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "namespace" && label.GetValue() == namespace {
					return metric.GetGauge().GetValue(), true
				}
			}
		}
	}
	return 0, false
}

func TestLastCalculatedIsSet(t *testing.T) {
	b := newBudget("web", "main", "4", "8Gi")
	status := reconcileOnce(t, b, nil)
	if status.LastCalculated == nil {
		t.Fatal("expected LastCalculated to be set")
	}
	if time.Since(status.LastCalculated.Time) > time.Minute {
		t.Fatal("LastCalculated looks stale")
	}
}

func TestDeleteMissingBudgetIsIgnored(t *testing.T) {
	s := testScheme(t)
	cli := fake.NewClientBuilder().WithScheme(s).Build()
	r := &ResourceBudgetReconciler{Client: cli, Scheme: s, Recorder: record.NewFakeRecorder(10)}
	_, err := r.Reconcile(context.Background(), reconcile.Request{
		NamespacedName: types.NamespacedName{Namespace: "web", Name: "ghost"},
	})
	if err != nil {
		t.Fatalf("missing budget should be a no-op, got %v", err)
	}
}

func TestBudgetNamespaceIsUsedInStatus(t *testing.T) {
	b := newBudget("payments", "main", "2", "2Gi")
	pods := []corev1.Pod{podWithRequests("payments", "api", 100, 128)}
	status := reconcileOnce(t, b, pods)
	if status.Pods != 1 {
		t.Fatalf("expected 1 pod, got %d", status.Pods)
	}
}

var _ = client.IgnoreNotFound
