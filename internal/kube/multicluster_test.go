package kube

import (
	"context"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestMultiContextListAndSelection(t *testing.T) {
	service := NewService(
		newContextClient("gold", "payments", true),
		newContextClient("golddr", "payments-dr", true),
	)
	if service.Context() != "" {
		t.Fatalf("unselected multi-context service Context() = %q", service.Context())
	}
	result, err := service.ListAll(context.Background(), "")
	if err != nil {
		t.Fatalf("ListAll() error = %v", err)
	}
	if len(result.Clusters) != 2 || len(result.Warnings) != 0 {
		t.Fatalf("ListAll() = %+v", result)
	}
	if result.Clusters[0].Context != "gold" || result.Clusters[1].Context != "golddr" {
		t.Fatalf("cluster context ordering = %+v", result.Clusters)
	}
	if _, err := service.ForContext(""); err == nil {
		t.Fatal("object selection without a context succeeded")
	}
	selected, err := service.ForContext("golddr")
	if err != nil {
		t.Fatal(err)
	}
	detail, err := selected.Get(context.Background(), "database", "payments-dr")
	if err != nil || detail.Summary.Context != "golddr" {
		t.Fatalf("selected Get() = %+v, %v", detail, err)
	}
	if _, err := service.ForContext("unknown"); err == nil {
		t.Fatal("unknown context was accepted")
	}
}

func TestMultiContextListReturnsPartialWarnings(t *testing.T) {
	service := NewService(
		newContextClient("gold", "payments", true),
		newContextClient("golddr", "payments-dr", false),
	)
	result, err := service.ListAll(context.Background(), "")
	if err != nil {
		t.Fatalf("ListAll() error = %v", err)
	}
	if len(result.Clusters) != 1 || result.Clusters[0].Name != "payments" {
		t.Fatalf("partial clusters = %+v", result.Clusters)
	}
	if len(result.Warnings) != 1 {
		t.Fatalf("warnings = %v", result.Warnings)
	}
}

func newContextClient(contextName, resourceName string, allowed bool) *Client {
	resource := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgres-operator.crunchydata.com/v1beta1", "kind": "PostgresCluster",
		"metadata": map[string]any{"name": resourceName, "namespace": "database", "generation": int64(1)},
		"status":   map[string]any{"observedGeneration": int64(1)},
	}}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{postgresClusterGVR: "PostgresClusterList"}, resource)
	kubernetesClient := kubernetesfake.NewSimpleClientset()
	kubernetesClient.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		review.Status.Allowed = allowed
		review.Status.Reason = "test policy"
		return true, review, nil
	})
	return &Client{Dynamic: dynamicClient, Kubernetes: kubernetesClient, Context: contextName}
}
