package kube

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egose/pg-manager/internal/jobs"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestPromoteStandbyRequiresExplicitSafetyConfirmations(t *testing.T) {
	service, dynamicClient := newActionService(t)
	request := ActionRequest{Action: ActionPromoteStandby}
	if err := service.ExecuteAction(context.Background(), "database", "example", request, ignoreActionProgress); err == nil {
		t.Fatal("promotion accepted without resource-name confirmation")
	}
	request.Confirm = "example"
	if err := service.ExecuteAction(context.Background(), "database", "example", request, ignoreActionProgress); err == nil {
		t.Fatal("promotion accepted without fencing attestation")
	}
	for _, action := range dynamicClient.Actions() {
		if action.GetVerb() == "patch" {
			t.Fatal("an unsafe validation attempt patched the resource")
		}
	}
}

func TestPromoteStandbySubmitsOneWayPatch(t *testing.T) {
	service, dynamicClient := newActionService(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := ActionRequest{Action: ActionPromoteStandby, Confirm: "example", OldPrimaryFenced: true}
	err := service.ExecuteAction(ctx, "database", "example", request, func(phase jobs.Phase, _ string) error {
		if phase == jobs.PhaseAccepted {
			cancel()
		}
		return nil
	})
	if err == nil {
		t.Fatal("expected the canceled readiness wait to return an error")
	}
	foundPatch := false
	for _, action := range dynamicClient.Actions() {
		if action.GetVerb() == "patch" {
			foundPatch = true
			patch := string(action.(k8stesting.PatchAction).GetPatch())
			if patch != `{"metadata":{"resourceVersion":"1"},"spec":{"standby":{"enabled":false}}}` {
				t.Fatalf("patch = %s", patch)
			}
		}
	}
	if !foundPatch {
		t.Fatal("promotion did not submit a patch")
	}
}

func TestActionsRequirePodVisibilityBeforePatching(t *testing.T) {
	for _, action := range []string{ActionStart, ActionShutdown, ActionPromoteStandby, ActionSwitchover} {
		t.Run(action, func(t *testing.T) {
			client := newFailoverClient("test", "example", action == ActionPromoteStandby, 1, true)
			client.Kubernetes.(*kubernetesfake.Clientset).PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("pod read denied"))
			})
			request := ActionRequest{Action: action, Confirm: "example", OldPrimaryFenced: true}
			err := NewService(client).ExecuteAction(t.Context(), "database", "example", request, ignoreActionProgress)
			if err == nil || !strings.Contains(err.Error(), "pod read denied") {
				t.Fatalf("action error = %v", err)
			}
			for _, request := range client.Dynamic.(*dynamicfake.FakeDynamicClient).Actions() {
				if request.GetVerb() == "patch" {
					t.Fatal("action submitted a patch without pod visibility")
				}
			}
		})
	}
}

func TestActionMarksOnlyDefinitivePatchErrorsRejected(t *testing.T) {
	for _, test := range []struct {
		name  string
		err   error
		phase jobs.Phase
	}{
		{"conflict", apierrors.NewConflict(postgresClusterGVR.GroupResource(), "example", errors.New("resource version changed")), jobs.PhaseRejected},
		{"timeout", context.DeadlineExceeded, jobs.PhaseSubmitting},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, client := newActionService(t)
			client.PrependReactor("patch", "postgresclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, test.err
			})
			var phase jobs.Phase
			err := service.ExecuteAction(t.Context(), "database", "example", ActionRequest{Action: ActionStart}, func(reported jobs.Phase, _ string) error {
				phase = reported
				return nil
			})
			if !errors.Is(err, test.err) || phase != test.phase {
				t.Fatalf("patch error = %v, phase = %s", err, phase)
			}
		})
	}
}

func TestActionDoesNotPatchWithoutARecordedSubmissionMarker(t *testing.T) {
	service, client := newActionService(t)
	storageError := errors.New("job store write failed")
	err := service.ExecuteAction(t.Context(), "database", "example", ActionRequest{Action: ActionStart}, func(phase jobs.Phase, _ string) error {
		if phase != jobs.PhaseSubmitting {
			t.Fatalf("unexpected action phase %s", phase)
		}
		return storageError
	})
	if !errors.Is(err, storageError) {
		t.Fatalf("action error = %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() == "patch" {
			t.Fatal("a patch was sent before its submission marker could be saved")
		}
	}
}

func TestSwitchoverReplacesPriorSettingsAndResolvesTargetInstance(t *testing.T) {
	for _, target := range []struct{ input, instance string }{
		{"", ""}, {"example-replica-0", "example-replica"}, {"example-replica", "example-replica"},
	} {
		t.Run(target.input, func(t *testing.T) {
			client := newFailoverClient("test", "example", false, 1, true)
			service := NewService(client)
			pods := client.Kubernetes.CoreV1().Pods("database")
			if _, err := pods.Create(context.Background(), testDataPod("example", "example-replica", "replica"), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			resource := service.resource("database")
			cluster, err := resource.Get(context.Background(), "example", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			cluster.SetAnnotations(map[string]string{switchoverTrigger: "previous"})
			previous := map[string]any{"enabled": true, "type": "Failover", "targetInstance": "old-instance"}
			setNestedField(t, cluster, previous, "spec", "patroni", "switchover")
			setNestedField(t, cluster, "previous", "status", "patroni", "switchover")
			if _, err := resource.Update(context.Background(), cluster, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request := ActionRequest{Action: ActionSwitchover, TargetInstance: target.input}
			if err := service.ExecuteAction(ctx, "database", "example", request, func(phase jobs.Phase, _ string) error {
				if phase == jobs.PhaseAccepted {
					cancel()
				}
				return nil
			}); !errors.Is(err, context.Canceled) {
				t.Fatalf("expected switchover patch before wait was canceled, got %v", err)
			}
			cluster, err = resource.Get(context.Background(), "example", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			trigger := cluster.GetAnnotations()[switchoverTrigger]
			mode, _, _ := unstructured.NestedString(cluster.Object, "spec", "patroni", "switchover", "type")
			instance, present, _ := unstructured.NestedString(cluster.Object, "spec", "patroni", "switchover", "targetInstance")
			if trigger == "" || trigger == "previous" || mode != "Switchover" || instance != target.instance || present != (target.instance != "") {
				t.Fatalf("switchover trigger=%q type=%q target=%q (present=%t)", trigger, mode, instance, present)
			}
		})
	}
}

func TestSwitchoverRejectsClusterWithoutReadyReplica(t *testing.T) {
	client := newFailoverClient("test", "example", false, 1, true)
	service := NewService(client)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	request := ActionRequest{Action: ActionSwitchover}
	if err := service.ExecuteAction(ctx, "database", "example", request, ignoreActionProgress); err == nil {
		t.Fatal("switchover accepted without a replica")
	}
	for _, action := range client.Dynamic.(*dynamicfake.FakeDynamicClient).Actions() {
		if action.GetVerb() == "patch" {
			t.Fatal("switchover patched a cluster without a replica")
		}
	}
}

func TestStartCompletesInStandbyMode(t *testing.T) {
	service := NewService(newFailoverClient("test", "example", true, 1, true))
	resource := service.resource("database")
	cluster, err := resource.Get(context.Background(), "example", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	setNestedField(t, cluster, true, "spec", "shutdown")
	if _, err := resource.Update(context.Background(), cluster, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := service.ExecuteAction(ctx, "database", "example", ActionRequest{Action: ActionStart}, ignoreActionProgress); err != nil {
		t.Fatal(err)
	}
	detail, err := service.Get(ctx, "database", "example")
	if err != nil || !detail.Summary.Standby || detail.Summary.Shutdown {
		t.Fatalf("started standby: detail=%+v err=%v", detail, err)
	}
}

func ignoreActionProgress(jobs.Phase, string) error { return nil }

func TestRunningActionWaitsForGenerationAndExactReadiness(t *testing.T) {
	service := NewService(newFailoverClient("test", "example", false, 1, true))
	detail, err := service.Get(context.Background(), "database", "example")
	if err != nil {
		t.Fatal(err)
	}
	change := actionChange{action: ActionStart, generation: 2}
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled on an observation preceding the accepted generation")
	}
	detail.Summary.Generation, detail.Summary.ObservedGeneration = 2, 2
	if ready, message := change.settled(detail); !ready {
		t.Fatalf("one ready instance and leader should settle: %s", message)
	}
	detail.Pods = append(detail.Pods, Pod{Name: "second-primary-0", Instance: "second-primary", Role: "master", Ready: true})
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled with two ready leaders")
	}
	detail.Pods = detail.Pods[:1]
	setNestedField(t, detail.Resource, []any{map[string]any{"name": "instance1", "replicas": int64(2)}}, "spec", "instances")
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled with one ready replica when two are configured")
	}
}

func TestSwitchoverWaitsForItsTriggerAndTarget(t *testing.T) {
	service := NewService(newFailoverClient("test", "example", false, 1, true))
	detail, err := service.Get(context.Background(), "database", "example")
	if err != nil {
		t.Fatal(err)
	}
	change := actionChange{action: ActionSwitchover, generation: 1, trigger: "new", previousPrimary: "old", targetInstance: "example-primary"}
	detail.Resource.SetAnnotations(map[string]string{switchoverTrigger: "new"})
	setNestedField(t, detail.Resource, "previous", "status", "patroni", "switchover")
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled before PGO acknowledged this trigger")
	}
	setNestedField(t, detail.Resource, "new", "status", "patroni", "switchover")
	change.targetInstance = "other-instance"
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled with an unexpected primary")
	}
	change.targetInstance = "example-primary"
	if ready, message := change.settled(detail); !ready {
		t.Fatalf("acknowledged switchover should settle with requested primary: %s", message)
	}
}

func TestShutdownRequiresObservedModeAndNoDataPods(t *testing.T) {
	client := newFailoverClient("test", "example", false, 0, true)
	service := NewService(client)
	proxy := testDataPod("example", "proxy", "pgbouncer")
	delete(proxy.Labels, "postgres-operator.crunchydata.com/data")
	if _, err := client.Kubernetes.CoreV1().Pods("database").Create(context.Background(), proxy, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	detail, err := service.Get(context.Background(), "database", "example")
	if err != nil {
		t.Fatal(err)
	}
	change := actionChange{action: ActionShutdown, generation: 1}
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled before shutdown mode was observed")
	}
	detail.Summary.Shutdown = true
	if ready, message := change.settled(detail); !ready {
		t.Fatalf("non-data pod prevented shutdown from settling: %s", message)
	}
	detail.Warning = "Pod status is unavailable"
	if ready, _ := change.settled(detail); ready {
		t.Fatal("settled when the absence of data pods could not be verified")
	}
}

func setNestedField(t *testing.T, resource *unstructured.Unstructured, value any, fields ...string) {
	t.Helper()
	if err := unstructured.SetNestedField(resource.Object, value, fields...); err != nil {
		t.Fatal(err)
	}
}

func newActionService(t *testing.T) (*Service, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	client := newFailoverClient("test", "example", true, 0, true)
	return NewService(client), client.Dynamic.(*dynamicfake.FakeDynamicClient)
}
