package kube

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ListResult contains cross-context clusters and non-fatal per-context warnings.
type ListResult struct {
	Contexts []string  `json:"contexts"`
	Clusters []Summary `json:"clusters"`
	Warnings []string  `json:"warnings,omitempty"`
}

// Condition is a relevant PostgresCluster status condition.
type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

// Summary is the UI/API representation of a PostgresCluster.
type Summary struct {
	Context            string      `json:"context"`
	Namespace          string      `json:"namespace"`
	Name               string      `json:"name"`
	PostgresVersion    string      `json:"postgresVersion,omitempty"`
	Instances          int         `json:"instances"`
	ReadyInstances     int         `json:"readyInstances"`
	Standby            bool        `json:"standby"`
	Shutdown           bool        `json:"shutdown"`
	Generation         int64       `json:"generation"`
	ObservedGeneration int64       `json:"observedGeneration"`
	CreatedAt          time.Time   `json:"createdAt"`
	Conditions         []Condition `json:"conditions,omitempty"`
}

// Pod summarizes a PGO data pod.
type Pod struct {
	Name     string `json:"name"`
	Instance string `json:"instance,omitempty"`
	Role     string `json:"role"`
	Ready    bool   `json:"ready"`
	Phase    string `json:"phase"`
}

// Detail contains a resource and its best-effort pod status.
type Detail struct {
	Summary  Summary                    `json:"summary"`
	Pods     []Pod                      `json:"pods,omitempty"`
	Warning  string                     `json:"warning,omitempty"`
	Resource *unstructured.Unstructured `json:"resource"`
}

// ActionRequest controls one explicit role/lifecycle operation.
type ActionRequest struct {
	Action           string `json:"action"`
	Confirm          string `json:"confirm,omitempty"`
	TargetInstance   string `json:"targetInstance,omitempty"`
	OldPrimaryFenced bool   `json:"oldPrimaryFenced,omitempty"`
}

// RequestError carries an HTTP-appropriate error without coupling the service to a web framework.
type RequestError struct {
	Status  int
	Code    string
	Message string
	Cause   error
}

func (e *RequestError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

func (e *RequestError) Unwrap() error { return e.Cause }

func badRequest(format string, args ...any) error {
	return &RequestError{Status: 400, Code: "invalid_request", Message: fmt.Sprintf(format, args...)}
}

func forbidden(verb, namespace, name, reason string) error {
	if reason == "" {
		reason = "access was not allowed"
	}
	target := strings.Trim(namespace+"/"+name, "/")
	return &RequestError{Status: 403, Code: "forbidden", Message: fmt.Sprintf("cannot %s postgresclusters %s: %s", verb, target, reason)}
}

func summarize(contextName string, resource *unstructured.Unstructured) Summary {
	summary := Summary{
		Context: contextName, Namespace: resource.GetNamespace(), Name: resource.GetName(),
		Generation: resource.GetGeneration(), CreatedAt: resource.GetCreationTimestamp().Time,
		Conditions: []Condition{},
	}
	summary.ObservedGeneration, _, _ = unstructured.NestedInt64(resource.Object, "status", "observedGeneration")
	summary.Shutdown, summary.Standby, _ = lifecycleModes(resource)
	if version, found, _ := unstructured.NestedFieldNoCopy(resource.Object, "spec", "postgresVersion"); found {
		summary.PostgresVersion = fmt.Sprint(version)
	}
	if instances, found, _ := unstructured.NestedSlice(resource.Object, "status", "instances"); found {
		for _, item := range instances {
			instance, ok := item.(map[string]any)
			if !ok {
				continue
			}
			summary.Instances += integer(instance["replicas"])
			summary.ReadyInstances += integer(instance["readyReplicas"])
		}
	}
	if conditions, found, _ := unstructured.NestedSlice(resource.Object, "status", "conditions"); found {
		for _, item := range conditions {
			condition, ok := item.(map[string]any)
			if !ok {
				continue
			}
			summary.Conditions = append(summary.Conditions, Condition{
				Type: stringValue(condition["type"]), Status: stringValue(condition["status"]),
				Reason: stringValue(condition["reason"]), Message: stringValue(condition["message"]),
			})
		}
	}
	return summary
}

func lifecycleModes(resource *unstructured.Unstructured) (shutdown, standby bool, err error) {
	shutdown, err = boolField(resource, false, "spec", "shutdown")
	if err != nil {
		return false, false, err
	}
	standbySpec, _, err := unstructured.NestedFieldNoCopy(resource.Object, "spec", "standby")
	if err != nil {
		return shutdown, false, err
	}
	// PGO defaults standby.enabled to true when a standby spec is present.
	standby, err = boolField(resource, standbySpec != nil, "spec", "standby", "enabled")
	return shutdown, standby, err
}

func boolField(resource *unstructured.Unstructured, fallback bool, fields ...string) (bool, error) {
	value, _, err := unstructured.NestedFieldNoCopy(resource.Object, fields...)
	if err != nil {
		return false, err
	}
	if value == nil {
		return fallback, nil
	}
	flag, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", strings.Join(fields, "."))
	}
	return flag, nil
}

func generationObserved(summary Summary) bool {
	return summary.Generation > 0 && summary.ObservedGeneration >= summary.Generation
}

func instancesReady(resource *unstructured.Unstructured) bool {
	desired, _, _ := unstructured.NestedSlice(resource.Object, "spec", "instances")
	observed, _, _ := unstructured.NestedSlice(resource.Object, "status", "instances")
	if len(desired) == 0 || len(desired) != len(observed) {
		return false
	}
	byName := make(map[string]map[string]any, len(observed))
	for _, observedSet := range observed {
		instance, ok := observedSet.(map[string]any)
		if !ok {
			return false
		}
		byName[stringValue(instance["name"])] = instance
	}
	for index, desiredSet := range desired {
		instance, ok := desiredSet.(map[string]any)
		if !ok {
			return false
		}
		name := stringValue(instance["name"])
		if name == "" {
			name = fmt.Sprintf("%02d", index)
		}
		replicas := 1 // PGO defaults each instance set to one replica.
		if instance["replicas"] != nil {
			replicas = integer(instance["replicas"])
		}
		status := byName[name]
		if replicas < 1 || replicas != integer(status["replicas"]) || replicas != integer(status["readyReplicas"]) {
			return false
		}
	}
	return true
}

func integer(value any) int {
	switch typed := value.(type) {
	case int64:
		return int(typed)
	case int32:
		return int(typed)
	case int:
		return typed
	case float64:
		return int(typed)
	default:
		return 0
	}
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}
