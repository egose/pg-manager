package kube

import (
	"context"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestServiceCreateGetUpdateDelete(t *testing.T) {
	resource := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgres-operator.crunchydata.com/v1beta1", "kind": "PostgresCluster",
		"metadata": map[string]any{"name": "example", "namespace": "database", "generation": int64(1), "resourceVersion": "1"},
		"spec":     map[string]any{"postgresVersion": int64(16)},
	}}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{postgresClusterGVR: "PostgresClusterList"})
	kubernetesClient := kubernetesfake.NewSimpleClientset()
	kubernetesClient.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		review.Status.Allowed = true
		return true, review, nil
	})
	service := NewService(&Client{Dynamic: dynamicClient, Kubernetes: kubernetesClient, Context: "test"})
	ctx := context.Background()
	if _, err := service.Create(ctx, resource.DeepCopy(), false); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	detail, err := service.Get(ctx, "database", "example")
	if err != nil || detail.Summary.Name != "example" {
		t.Fatalf("Get() = %+v, %v", detail, err)
	}
	list, err := service.List(ctx, "database")
	if err != nil || len(list) != 1 {
		t.Fatalf("List() = %+v, %v", list, err)
	}
	update := resource.DeepCopy()
	update.SetResourceVersion(detail.Resource.GetResourceVersion())
	if _, err := service.Update(ctx, "database", "example", update, false); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if err := service.Delete(ctx, "database", "example", "wrong", false); err == nil {
		t.Fatal("Delete() accepted invalid confirmation")
	}
	if err := service.Delete(ctx, "database", "example", "example", false); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := dynamicClient.Resource(postgresClusterGVR).Namespace("database").Get(ctx, "example", metav1.GetOptions{}); err == nil {
		t.Fatal("resource still exists")
	}
}

func TestUpdateProtectsLifecycleChanges(t *testing.T) {
	for _, test := range []struct {
		name    string
		standby bool
		edit    func(*testing.T, *unstructured.Unstructured)
		wantErr string
	}{
		{name: "shutdown", edit: func(t *testing.T, resource *unstructured.Unstructured) {
			setNestedField(t, resource, true, "spec", "shutdown")
		}, wantErr: "start or shutdown action"},
		{name: "promotion by omission", standby: true, edit: func(_ *testing.T, resource *unstructured.Unstructured) {
			unstructured.RemoveNestedField(resource.Object, "spec", "standby")
		}, wantErr: "cannot change standby mode"},
		{name: "standby by default", edit: func(_ *testing.T, resource *unstructured.Unstructured) {
			unstructured.RemoveNestedField(resource.Object, "spec", "standby", "enabled")
		}, wantErr: "cannot change standby mode"},
		{name: "switchover trigger", edit: func(_ *testing.T, resource *unstructured.Unstructured) {
			resource.SetAnnotations(map[string]string{switchoverTrigger: "new"})
		}, wantErr: "switchover action"},
		{name: "enabled switchover settings", edit: func(t *testing.T, resource *unstructured.Unstructured) {
			setNestedField(t, resource, "new-instance", "spec", "patroni", "switchover", "targetInstance")
		}, wantErr: "switchover action"},
		{name: "missing resource version", edit: func(_ *testing.T, resource *unstructured.Unstructured) {
			resource.SetResourceVersion("")
		}, wantErr: "metadata.resourceVersion is required"},
		{name: "stale resource version", edit: func(_ *testing.T, resource *unstructured.Unstructured) {
			resource.SetResourceVersion("old-version")
		}, wantErr: "metadata.resourceVersion has changed"},
		{name: "ordinary update", edit: func(_ *testing.T, resource *unstructured.Unstructured) {
			resource.SetLabels(map[string]string{"team": "database"})
		}},
		{name: "disarm pending switchover", edit: func(t *testing.T, resource *unstructured.Unstructured) {
			setNestedField(t, resource, false, "spec", "patroni", "switchover", "enabled")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := newFailoverClient("test", "example", test.standby, 0, true)
			service := NewService(client)
			ctx := context.Background()
			resource := service.resource("database")
			current, err := resource.Get(ctx, "example", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			setNestedField(t, current, map[string]any{"enabled": true, "type": "Switchover"}, "spec", "patroni", "switchover")
			current.SetAnnotations(map[string]string{switchoverTrigger: "previous"})
			if _, err := resource.Update(ctx, current, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			dynamicClient := client.Dynamic.(*dynamicfake.FakeDynamicClient)
			dynamicClient.ClearActions()
			test.edit(t, current)
			_, err = service.Update(ctx, "database", "example", current, false)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("edit should be allowed: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Update() error = %v, want %s", err, test.wantErr)
			}
			for _, action := range dynamicClient.Actions() {
				if action.GetVerb() == "update" {
					t.Fatal("blocked edit reached Kubernetes")
				}
			}
		})
	}
}

func TestWritesRejectUnsupportedAPIVersionWithoutRewriting(t *testing.T) {
	client := newFailoverClient("test", "example", false, 0, true)
	service := NewService(client)
	detail, err := service.Get(t.Context(), "database", "example")
	if err != nil {
		t.Fatal(err)
	}
	manifest := detail.Resource
	manifest.SetAPIVersion(pgoGroup + "/v1")
	dynamicClient := client.Dynamic.(*dynamicfake.FakeDynamicClient)
	dynamicClient.ClearActions()
	_, createError := service.Create(t.Context(), manifest, true)
	_, updateError := service.Update(t.Context(), "database", "example", manifest, true)
	for _, err := range []error{createError, updateError} {
		if err == nil || !strings.Contains(err.Error(), "apiVersion must be "+pgoGroup+"/v1beta1") {
			t.Fatalf("unsupported apiVersion error = %v", err)
		}
	}
	if len(dynamicClient.Actions()) != 0 || manifest.GetAPIVersion() != pgoGroup+"/v1" {
		t.Fatal("unsupported manifest reached Kubernetes or was modified")
	}
}

func TestSummarize(t *testing.T) {
	resource := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "example", "namespace": "database", "generation": int64(3)},
		"spec":     map[string]any{"standby": map[string]any{"enabled": true}},
		"status": map[string]any{"observedGeneration": int64(3), "instances": []any{
			map[string]any{"replicas": int64(2), "readyReplicas": int64(1)},
		}},
	}}
	summary := summarize("test", resource)
	if !summary.Standby || summary.Instances != 2 || summary.ReadyInstances != 1 || summary.ObservedGeneration != 3 {
		t.Fatalf("summarize() = %+v", summary)
	}
}
