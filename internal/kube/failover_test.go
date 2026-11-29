package kube

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

func TestFailoverPreflightPassesKubernetesChecks(t *testing.T) {
	source := newFailoverClient("gold", "source", false, 1, true)
	target := newFailoverClient("golddr", "target", true, 1, true)
	plan, err := NewService(source, target).PreflightFailover(context.Background(), FailoverPreflightRequest{
		Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
		Target: ClusterRef{Context: "golddr", Namespace: "database", Name: "target"},
	})
	if err != nil {
		t.Fatalf("PreflightFailover() error = %v", err)
	}
	if !plan.KubernetesReady || plan.SourcePrimaryPod != "source-primary-0" {
		t.Fatalf("PreflightFailover() = %+v", plan)
	}
	sourceActions := source.Dynamic.(*dynamicfake.FakeDynamicClient).Actions()
	targetActions := target.Dynamic.(*dynamicfake.FakeDynamicClient).Actions()
	for _, action := range append(sourceActions, targetActions...) {
		switch action.GetVerb() {
		case "create", "update", "patch", "delete":
			t.Fatalf("read-only preflight mutated a resource: %s", action.GetVerb())
		}
	}
	if len(plan.ExternalGates) != 6 || len(plan.Steps) != 9 || plan.ExternalGates[2] != "verify-source-fencing" {
		t.Fatalf("external plan is incomplete: %+v", plan)
	}
	if plan.ExternalGates[0] != "verify-target-replication-lineage" || !strings.Contains(plan.Steps[0], "target follows this source") {
		t.Fatalf("lineage verification must come before source changes: %+v", plan)
	}
}

func TestFailoverPreflightRequiresLiveTargetPods(t *testing.T) {
	for _, leaders := range []int{0, 2} {
		plan, err := NewService(
			newFailoverClient("gold", "source", false, 1, true),
			newFailoverClient("golddr", "target", true, leaders, true),
		).PreflightFailover(t.Context(), FailoverPreflightRequest{
			Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
			Target: ClusterRef{Context: "golddr", Namespace: "database", Name: "target"},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertFailedCheck(t, plan, "target.singleStandbyLeader")
		assertFailedCheck(t, plan, "target.liveReadyInstances")
	}
}

func TestFailoverPreflightChecksTargetBeforeStalledSourceDeadline(t *testing.T) {
	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		select {
		case <-request.Context().Done():
		case <-release:
		}
	}))
	defer stalled.Close()
	defer close(release)
	source := newFailoverClient("gold", "source", false, 1, true)
	var err error
	source.Kubernetes, err = kubernetes.NewForConfig(&rest.Config{Host: stalled.URL})
	if err != nil {
		t.Fatal(err)
	}
	target := newFailoverClient("golddr", "target", true, 1, true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	target.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("get", "postgresclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		if err := ctx.Err(); err != nil {
			return true, nil, err
		}
		return false, nil, nil
	})
	plan, err := NewService(source, target).PreflightFailover(ctx, FailoverPreflightRequest{
		Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
		Target: ClusterRef{Context: "golddr", Namespace: "database", Name: "target"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFailedCheck(t, plan, "source.access")
	assertFailedCheck(t, plan, "source.patchAuthorization")
	for _, check := range plan.Checks {
		if check.Name == "target.singleStandbyLeader" && check.Status == "passed" {
			return
		}
	}
	t.Fatalf("stalled source prevented the target read: %+v", plan.Checks)
}

func TestFailoverPreflightRejectsNonStandbyTarget(t *testing.T) {
	plan, err := NewService(
		newFailoverClient("gold", "source", false, 1, true),
		newFailoverClient("golddr", "target", false, 0, true),
	).PreflightFailover(context.Background(), FailoverPreflightRequest{
		Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
		Target: ClusterRef{Context: "golddr", Namespace: "database", Name: "target"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFailedCheck(t, plan, "target.standby")
}

func TestFailoverPreflightRejectsMultipleSourcePrimaries(t *testing.T) {
	plan, err := NewService(
		newFailoverClient("gold", "source", false, 2, true),
		newFailoverClient("golddr", "target", true, 1, true),
	).PreflightFailover(context.Background(), FailoverPreflightRequest{
		Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
		Target: ClusterRef{Context: "golddr", Namespace: "database", Name: "target"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFailedCheck(t, plan, "source.singlePrimary")
}

func TestFailoverPreflightChecksPatchAuthorization(t *testing.T) {
	plan, err := NewService(
		newFailoverClient("gold", "source", false, 1, false),
		newFailoverClient("golddr", "target", true, 1, true),
	).PreflightFailover(context.Background(), FailoverPreflightRequest{
		Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
		Target: ClusterRef{Context: "golddr", Namespace: "database", Name: "target"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFailedCheck(t, plan, "source.patchAuthorization")
}

func TestFailoverPreflightRequiresDifferentContexts(t *testing.T) {
	service := NewService(newFailoverClient("gold", "source", false, 1, true))
	_, err := service.PreflightFailover(context.Background(), FailoverPreflightRequest{
		Source: ClusterRef{Context: "gold", Namespace: "database", Name: "source"},
		Target: ClusterRef{Context: "gold", Namespace: "database", Name: "target"},
	})
	if err == nil {
		t.Fatal("same-context failover was accepted")
	}
}

func assertFailedCheck(t *testing.T, plan *FailoverPlan, name string) {
	t.Helper()
	if plan.KubernetesReady {
		t.Fatalf("KubernetesReady = true; checks = %+v", plan.Checks)
	}
	for _, check := range plan.Checks {
		if check.Name == name && check.Status == "failed" {
			return
		}
	}
	t.Fatalf("check %s did not fail: %+v", name, plan.Checks)
}

func newFailoverClient(contextName, name string, standby bool, primaryCount int, allowPatch bool) *Client {
	standbySpec := map[string]any{"enabled": standby}
	if standby {
		standbySpec["repoName"] = "repo2"
	}
	resource := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgres-operator.crunchydata.com/v1beta1", "kind": "PostgresCluster",
		"metadata": map[string]any{"name": name, "namespace": "database", "generation": int64(1), "uid": "uid-" + name, "resourceVersion": "1"},
		"spec": map[string]any{
			"postgresVersion": int64(16), "standby": standbySpec,
			"instances": []any{map[string]any{"name": "instance1", "replicas": int64(1)}},
		},
		"status": map[string]any{
			"observedGeneration": int64(1),
			"instances":          []any{map[string]any{"name": "instance1", "replicas": int64(1), "readyReplicas": int64(1)}},
		},
	}}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{postgresClusterGVR: "PostgresClusterList"}, resource)
	objects := []runtime.Object{}
	for index := 0; index < primaryCount; index++ {
		instance := name + "-primary"
		if index > 0 {
			instance = name + "-primary-2"
		}
		objects = append(objects, testDataPod(name, instance, "master"))
	}
	kubernetesClient := kubernetesfake.NewSimpleClientset(objects...)
	kubernetesClient.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		review.Status.Allowed = allowPatch || review.Spec.ResourceAttributes.Verb != "patch"
		review.Status.Reason = "test policy"
		return true, review, nil
	})
	return &Client{Dynamic: dynamicClient, Kubernetes: kubernetesClient, Context: contextName}
}

func testDataPod(cluster, instance, role string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: instance + "-0", Namespace: "database",
			Labels: map[string]string{
				"postgres-operator.crunchydata.com/cluster":  cluster,
				"postgres-operator.crunchydata.com/data":     "postgres",
				"postgres-operator.crunchydata.com/instance": instance,
				"postgres-operator.crunchydata.com/role":     role,
			},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
}
