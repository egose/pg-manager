package kube

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/egose/pg-manager/internal/jobs"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	ActionSwitchover     = "switchover"
	ActionPromoteStandby = "promote-standby"
	ActionShutdown       = "shutdown"
	ActionStart          = "start"
)

// ValidateAction checks request fields before a job is created or an action is executed.
func ValidateAction(namespace, name string, request ActionRequest) error {
	if err := validateNames(namespace, name); err != nil {
		return err
	}
	switch request.Action {
	case ActionPromoteStandby:
		if request.Confirm != name {
			return badRequest("promotion confirmation must exactly match resource name %q", name)
		}
		if !request.OldPrimaryFenced {
			return badRequest("promotion requires oldPrimaryFenced=true after independent verification")
		}
	case ActionShutdown:
		if request.Confirm != name {
			return badRequest("shutdown confirmation must exactly match resource name %q", name)
		}
	case ActionSwitchover:
		if request.TargetInstance != "" && len(validation.IsDNS1123Subdomain(request.TargetInstance)) != 0 {
			return badRequest("targetInstance must be a valid pod or instance name")
		}
	case ActionStart:
	default:
		return badRequest("unsupported action %q", request.Action)
	}
	return nil
}

// ExecuteAction performs one explicit operation and waits for Kubernetes-visible settling.
// It intentionally does not claim to verify SQL writability, replication freshness, DNS, or fencing.
func (s *Service) ExecuteAction(ctx context.Context, namespace, name string, request ActionRequest, report jobs.Reporter) error {
	if err := ValidateAction(namespace, name, request); err != nil {
		return err
	}
	if err := s.authorize(ctx, "patch", namespace, name); err != nil {
		return err
	}
	detail, err := s.Get(ctx, namespace, name)
	if err != nil {
		return err
	}
	if detail.Warning != "" {
		return fmt.Errorf("cannot observe %s for PostgresCluster %s/%s: %s", request.Action, namespace, name, detail.Warning)
	}

	change := actionChange{action: request.Action, standby: detail.Summary.Standby}
	metadata := map[string]any{}
	if version := detail.Resource.GetResourceVersion(); version != "" {
		metadata["resourceVersion"] = version
	}
	spec := map[string]any{}
	switch request.Action {
	case ActionSwitchover:
		if detail.Summary.Standby || detail.Summary.Shutdown {
			return badRequest("switchover requires an active, running PostgresCluster")
		}
		primary, count := readyPrimary(detail)
		if count != 1 || primary.Instance == "" {
			return badRequest("switchover requires exactly one visible ready primary instance; check pod RBAC and cluster health")
		}
		previousTrigger := detail.Resource.GetAnnotations()[switchoverTrigger]
		enabled, _, _ := unstructured.NestedBool(detail.Resource.Object, "spec", "patroni", "switchover", "enabled")
		if enabled && previousTrigger != "" && observedSwitchover(detail.Resource) != previousTrigger {
			return badRequest("a previous PGO switchover request is still pending")
		}
		target, err := switchoverInstance(detail, request.TargetInstance, primary.Instance)
		if err != nil {
			return err
		}
		change.trigger = rand.Text()
		change.previousPrimary = primary.Instance
		change.targetInstance = target
		metadata["annotations"] = map[string]any{switchoverTrigger: change.trigger}
		// Null removes an old target from the merge patch when no target is requested.
		switchover := map[string]any{"enabled": true, "type": "Switchover", "targetInstance": nil}
		if target != "" {
			switchover["targetInstance"] = target
		}
		spec["patroni"] = map[string]any{"switchover": switchover}
	case ActionPromoteStandby:
		if !detail.Summary.Standby {
			return badRequest("PostgresCluster %s/%s is not a standby", namespace, name)
		}
		if detail.Summary.Shutdown {
			return badRequest("promotion requires a running standby")
		}
		change.standby = false
		spec["standby"] = map[string]any{"enabled": false}
	case ActionShutdown:
		spec["shutdown"] = true
	case ActionStart:
		spec["shutdown"] = false
	}

	patch := map[string]any{"spec": spec}
	if len(metadata) != 0 {
		patch["metadata"] = metadata
	}
	encoded, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("encode Kubernetes patch: %w", err)
	}
	if err := report(jobs.PhaseSubmitting, fmt.Sprintf("submitting %s patch to Kubernetes", request.Action)); err != nil {
		return fmt.Errorf("record action before submitting patch: %w", err)
	}
	applied, err := s.resource(namespace).Patch(ctx, name, types.MergePatchType, encoded, metav1.PatchOptions{FieldManager: fieldManager})
	if err != nil {
		submitError := fmt.Errorf("submit %s for PostgresCluster %s/%s: %w", request.Action, namespace, name, err)
		var status apierrors.APIStatus
		if errors.As(err, &status) {
			code := status.Status().Code
			if code >= 400 && code < 500 && code != http.StatusRequestTimeout {
				return errors.Join(submitError, report(jobs.PhaseRejected, submitError.Error()))
			}
		}
		return submitError
	}
	change.uid = applied.GetUID()
	change.generation = applied.GetGeneration()
	if err := report(jobs.PhaseAccepted, fmt.Sprintf("%s patch accepted; waiting for Kubernetes state to settle", request.Action)); err != nil {
		return fmt.Errorf("record accepted Kubernetes patch: %w", err)
	}
	return s.waitForAction(ctx, namespace, name, change, report)
}

func switchoverInstance(detail *Detail, requested, currentPrimary string) (string, error) {
	for _, pod := range detail.Pods {
		if pod.Role != "replica" || !pod.Ready || pod.Instance == "" || pod.Instance == currentPrimary {
			continue
		}
		if requested == "" {
			return "", nil // Let PGO choose among the eligible replicas.
		}
		if pod.Name == requested || pod.Instance == requested {
			return pod.Instance, nil
		}
	}
	if requested == "" {
		return "", badRequest("switchover requires a visible ready replica")
	}
	return "", badRequest("switchover target %q must name a ready replica pod or instance in the cluster", requested)
}

func observedSwitchover(resource *unstructured.Unstructured) string {
	token, _, _ := unstructured.NestedString(resource.Object, "status", "patroni", "switchover")
	return token
}

type actionChange struct {
	action          string
	standby         bool
	uid             types.UID
	generation      int64
	trigger         string
	previousPrimary string
	targetInstance  string
}

func (s *Service) waitForAction(ctx context.Context, namespace, name string, change actionChange, report jobs.Reporter) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	stable := 0
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for PostgresCluster %s: %w", change.action, err)
		}
		detail, err := s.Get(ctx, namespace, name)
		var settled bool
		var message string
		if err == nil {
			if detail.Resource.GetUID() != change.uid {
				return fmt.Errorf("PostgresCluster %s/%s was replaced while waiting for %s", namespace, name, change.action)
			}
			settled, message = change.settled(detail)
		} else {
			message = err.Error()
		}
		if settled {
			stable++
		} else {
			stable = 0
		}
		if err := report(jobs.PhaseAccepted, message); err != nil {
			return fmt.Errorf("record action observation: %w", err)
		}
		if stable >= 2 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for PostgresCluster %s: %w", change.action, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (change actionChange) settled(detail *Detail) (bool, string) {
	summary := detail.Summary
	if summary.Generation < change.generation || !generationObserved(summary) {
		return false, fmt.Sprintf("waiting for operator to observe the accepted change; generation=%d/%d", summary.ObservedGeneration, summary.Generation)
	}
	shutdown := change.action == ActionShutdown
	if summary.Shutdown != shutdown || summary.Standby != change.standby {
		return false, fmt.Sprintf("waiting for the requested cluster mode; shutdown=%t standby=%t", summary.Shutdown, summary.Standby)
	}
	if detail.Warning != "" {
		return false, detail.Warning
	}
	if shutdown {
		if len(detail.Pods) == 0 {
			return true, "operator observed shutdown and no data pods remain"
		}
		return false, fmt.Sprintf("waiting for shutdown; %d data pods remain", len(detail.Pods))
	}
	primary, count := readyPrimary(detail)
	if count != 1 || !instancesReady(detail.Resource) {
		return false, fmt.Sprintf("waiting for configured instances to be ready and exactly one ready leader; reported ready instances=%d/%d leaders=%d", summary.ReadyInstances, summary.Instances, count)
	}
	if change.trigger != "" {
		if detail.Resource.GetAnnotations()[switchoverTrigger] != change.trigger || observedSwitchover(detail.Resource) != change.trigger {
			return false, "waiting for PGO to acknowledge the switchover trigger"
		}
		if primary.Instance == "" || primary.Instance == change.previousPrimary || (change.targetInstance != "" && primary.Instance != change.targetInstance) {
			return false, fmt.Sprintf("waiting for the requested switchover; current primary=%s", primary.Name)
		}
	}
	return true, fmt.Sprintf("leader=%s instances=%d/%d generation=%d/%d", primary.Name, summary.ReadyInstances, summary.Instances, summary.ObservedGeneration, summary.Generation)
}
