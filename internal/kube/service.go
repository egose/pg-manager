package kube

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

const (
	pgoGroup          = "postgres-operator.crunchydata.com"
	pgoClusterLabel   = pgoGroup + "/cluster"
	pgoDataLabel      = pgoGroup + "/data"
	pgoInstanceLabel  = pgoGroup + "/instance"
	pgoRoleLabel      = pgoGroup + "/role"
	switchoverTrigger = pgoGroup + "/trigger-switchover"
	fieldManager      = "pg-manager"
)

var postgresClusterGVR = schema.GroupVersionResource{
	Group: pgoGroup, Version: "v1beta1", Resource: "postgresclusters",
}

// Service provides authenticated PostgresCluster operations for configured Kubernetes contexts.
type Service struct {
	client  *Client
	clients map[string]*Client
}

func NewService(clients ...*Client) *Service {
	service := &Service{clients: make(map[string]*Client, len(clients))}
	for _, client := range clients {
		if client != nil {
			service.clients[client.Context] = client
		}
	}
	if len(service.clients) == 1 {
		for _, client := range service.clients {
			service.client = client
		}
	}
	return service
}

// Context returns the selected context, or an empty string for an unselected multi-context service.
func (s *Service) Context() string {
	if s.client == nil {
		return ""
	}
	return s.client.Context
}

// Contexts returns all configured context names in deterministic order.
func (s *Service) Contexts() []string {
	result := make([]string, 0, len(s.clients))
	for contextName := range s.clients {
		result = append(result, contextName)
	}
	sort.Strings(result)
	return result
}

// ForContext selects one configured context. It is required for object-specific operations
// when the server has more than one context.
func (s *Service) ForContext(requested string) (*Service, error) {
	if requested == "" && s.client != nil {
		return s, nil
	}
	if requested == "" {
		return nil, badRequest("context is required when multiple Kubernetes contexts are configured")
	}
	client, ok := s.clients[requested]
	if !ok {
		return nil, badRequest("context %q is not configured; available contexts: %s", requested, strings.Join(s.Contexts(), ", "))
	}
	return &Service{client: client, clients: s.clients}, nil
}

// Ready succeeds when at least one configured Kubernetes API is reachable.
func (s *Service) Ready(ctx context.Context) error {
	if len(s.clients) == 0 {
		return fmt.Errorf("no Kubernetes contexts are configured")
	}
	if s.client != nil {
		return s.client.Ready(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, len(s.clients))
	for name, client := range s.clients {
		go func() {
			err := client.Ready(ctx)
			if err != nil {
				err = fmt.Errorf("context %s: %w", name, err)
			}
			results <- err
		}()
	}
	var readinessErrors []error
	for range s.clients {
		err := <-results
		if err == nil {
			return nil
		}
		readinessErrors = append(readinessErrors, err)
	}
	return errors.Join(readinessErrors...)
}

func (s *Service) List(ctx context.Context, namespace string) ([]Summary, error) {
	if err := s.authorize(ctx, "list", namespace, ""); err != nil {
		return nil, err
	}
	list, err := s.resource(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list PostgresClusters: %w", err)
	}
	result := make([]Summary, 0, len(list.Items))
	for index := range list.Items {
		result = append(result, summarize(s.client.Context, &list.Items[index]))
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Namespace == result[j].Namespace {
			return result[i].Name < result[j].Name
		}
		return result[i].Namespace < result[j].Namespace
	})
	return result, nil
}

// ListAll queries contexts concurrently and returns warnings when only some contexts succeed.
func (s *Service) ListAll(ctx context.Context, namespace string) (ListResult, error) {
	contexts := s.Contexts()
	if s.client != nil {
		contexts = []string{s.client.Context}
	}
	if len(contexts) == 0 {
		return ListResult{}, fmt.Errorf("no Kubernetes contexts are configured")
	}
	type contextResult struct {
		contextName string
		clusters    []Summary
		err         error
	}
	results := make(chan contextResult, len(contexts))
	for _, contextName := range contexts {
		go func() {
			selected, err := s.ForContext(contextName)
			if err != nil {
				results <- contextResult{contextName: contextName, err: err}
				return
			}
			clusters, err := selected.List(ctx, namespace)
			results <- contextResult{contextName: contextName, clusters: clusters, err: err}
		}()
	}
	result := ListResult{Contexts: contexts, Clusters: []Summary{}}
	var lastError error
	failureStatus := http.StatusForbidden
	for range contexts {
		item := <-results
		if item.err != nil {
			lastError = fmt.Errorf("%s: %w", item.contextName, item.err)
			result.Warnings = append(result.Warnings, lastError.Error())
			if !permissionDenied(item.err) {
				failureStatus = http.StatusServiceUnavailable
			}
			continue
		}
		result.Clusters = append(result.Clusters, item.clusters...)
	}
	sort.Slice(result.Clusters, func(i, j int) bool {
		left, right := result.Clusters[i], result.Clusters[j]
		if left.Context != right.Context {
			return left.Context < right.Context
		}
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		return left.Name < right.Name
	})
	sort.Strings(result.Warnings)
	if len(result.Warnings) == len(contexts) {
		if len(contexts) == 1 {
			return result, lastError
		}
		return result, &RequestError{
			Status: failureStatus, Code: "cluster_inventory_unavailable",
			Message: "no Kubernetes context could list PostgresClusters: " + strings.Join(result.Warnings, "; "),
		}
	}
	return result, nil
}

func (s *Service) Get(ctx context.Context, namespace, name string) (*Detail, error) {
	if err := validateNames(namespace, name); err != nil {
		return nil, err
	}
	resource, err := s.getResource(ctx, namespace, name)
	if err != nil {
		return nil, err
	}
	detail := &Detail{Summary: summarize(s.client.Context, resource), Resource: resource, Pods: []Pod{}}
	pods, err := s.client.Kubernetes.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set{pgoClusterLabel: name, pgoDataLabel: "postgres"}.String(),
	})
	if err != nil {
		detail.Warning = fmt.Sprintf("Pod status is unavailable: %v", err)
		return detail, nil
	}
	for _, item := range pods.Items {
		detail.Pods = append(detail.Pods, Pod{
			Name: item.Name, Instance: item.Labels[pgoInstanceLabel], Role: item.Labels[pgoRoleLabel],
			Ready: podReady(item), Phase: string(item.Status.Phase),
		})
	}
	sort.Slice(detail.Pods, func(i, j int) bool { return detail.Pods[i].Name < detail.Pods[j].Name })
	return detail, nil
}

func (s *Service) getResource(ctx context.Context, namespace, name string) (*unstructured.Unstructured, error) {
	if err := s.authorize(ctx, "get", namespace, name); err != nil {
		return nil, err
	}
	resource, err := s.resource(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get PostgresCluster %s/%s: %w", namespace, name, err)
	}
	return resource, nil
}

func (s *Service) Create(ctx context.Context, resource *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if err := validateResource(resource); err != nil {
		return nil, err
	}
	namespace, name := resource.GetNamespace(), resource.GetName()
	if err := s.authorize(ctx, "create", namespace, name); err != nil {
		return nil, err
	}
	options := metav1.CreateOptions{FieldManager: fieldManager}
	if dryRun {
		options.DryRun = []string{metav1.DryRunAll}
	}
	created, err := s.resource(namespace).Create(ctx, resource, options)
	if err != nil {
		return nil, fmt.Errorf("create PostgresCluster %s/%s: %w", namespace, name, err)
	}
	return created, nil
}

func (s *Service) Update(ctx context.Context, namespace, name string, resource *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if err := validateNames(namespace, name); err != nil {
		return nil, err
	}
	if err := validateResource(resource); err != nil {
		return nil, err
	}
	if resource.GetName() != name || resource.GetNamespace() != namespace {
		return nil, badRequest("request path and resource metadata name/namespace must match")
	}
	if resource.GetResourceVersion() == "" {
		return nil, badRequest("metadata.resourceVersion is required for an update")
	}
	if err := s.authorize(ctx, "update", namespace, name); err != nil {
		return nil, err
	}
	current, err := s.getResource(ctx, namespace, name)
	if err != nil {
		return nil, err
	}
	if current.GetResourceVersion() != resource.GetResourceVersion() {
		return nil, apierrors.NewConflict(postgresClusterGVR.GroupResource(), name, fmt.Errorf("metadata.resourceVersion has changed; reload the resource before updating"))
	}
	if err := validateActionChanges(current, resource); err != nil {
		return nil, err
	}
	options := metav1.UpdateOptions{FieldManager: fieldManager}
	if dryRun {
		options.DryRun = []string{metav1.DryRunAll}
	}
	updated, err := s.resource(namespace).Update(ctx, resource, options)
	if err != nil {
		return nil, fmt.Errorf("update PostgresCluster %s/%s: %w", namespace, name, err)
	}
	return updated, nil
}

func validateActionChanges(current, requested *unstructured.Unstructured) error {
	currentShutdown, currentStandby, err := lifecycleModes(current)
	if err != nil {
		return fmt.Errorf("read current lifecycle fields: %w", err)
	}
	shutdown, standby, err := lifecycleModes(requested)
	if err != nil {
		return badRequest("invalid lifecycle fields: %v", err)
	}
	if shutdown != currentShutdown {
		return badRequest("use the start or shutdown action to change spec.shutdown")
	}
	if standby != currentStandby {
		return badRequest("manifest updates cannot change standby mode; use the promote-standby action to promote")
	}
	trigger := requested.GetAnnotations()[switchoverTrigger]
	if trigger != "" && trigger != current.GetAnnotations()[switchoverTrigger] {
		return badRequest("use the switchover action to set the PGO switchover trigger")
	}
	currentSwitchover, _, _ := unstructured.NestedFieldNoCopy(current.Object, "spec", "patroni", "switchover")
	switchover, _, _ := unstructured.NestedFieldNoCopy(requested.Object, "spec", "patroni", "switchover")
	enabled, _, err := unstructured.NestedBool(requested.Object, "spec", "patroni", "switchover", "enabled")
	if err != nil {
		return badRequest("invalid switchover fields: %v", err)
	}
	if enabled && !reflect.DeepEqual(switchover, currentSwitchover) {
		return badRequest("use the switchover action to change enabled switchover settings")
	}
	return nil
}

func (s *Service) Delete(ctx context.Context, namespace, name, confirmation string, dryRun bool) error {
	if err := validateNames(namespace, name); err != nil {
		return err
	}
	if confirmation != name {
		return badRequest("delete confirmation must exactly match resource name %q", name)
	}
	if err := s.authorize(ctx, "delete", namespace, name); err != nil {
		return err
	}
	options := metav1.DeleteOptions{}
	if dryRun {
		options.DryRun = []string{metav1.DryRunAll}
	}
	if err := s.resource(namespace).Delete(ctx, name, options); err != nil {
		return fmt.Errorf("delete PostgresCluster %s/%s: %w", namespace, name, err)
	}
	return nil
}

func (s *Service) resource(namespace string) dynamic.ResourceInterface {
	return s.client.Dynamic.Resource(postgresClusterGVR).Namespace(namespace)
}

func (s *Service) authorize(ctx context.Context, verb, namespace, name string) error {
	if s.client == nil {
		return badRequest("context is required when multiple Kubernetes contexts are configured")
	}
	review := &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{
		ResourceAttributes: &authv1.ResourceAttributes{
			Namespace: namespace, Verb: verb, Group: postgresClusterGVR.Group,
			Resource: postgresClusterGVR.Resource, Name: name,
		},
	}}
	result, err := s.client.Kubernetes.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		status := http.StatusServiceUnavailable
		if permissionDenied(err) {
			status = http.StatusForbidden
		}
		return &RequestError{Status: status, Code: "authorization_unavailable", Message: "Kubernetes authorization check failed", Cause: err}
	}
	if !result.Status.Allowed {
		return forbidden(verb, namespace, name, result.Status.Reason)
	}
	return nil
}

func permissionDenied(err error) bool {
	var requestError *RequestError
	if errors.As(err, &requestError) {
		return requestError.Status == http.StatusForbidden
	}
	return apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err)
}

func validateResource(resource *unstructured.Unstructured) error {
	if resource == nil {
		return badRequest("a PostgresCluster JSON resource is required")
	}
	if resource.GetKind() != "PostgresCluster" {
		return badRequest("kind must be PostgresCluster")
	}
	supportedVersion := postgresClusterGVR.GroupVersion().String()
	if resource.GetAPIVersion() != supportedVersion {
		return badRequest("apiVersion must be %s", supportedVersion)
	}
	return validateNames(resource.GetNamespace(), resource.GetName())
}

func validateNames(namespace, name string) error {
	if strings.TrimSpace(namespace) == "" || strings.TrimSpace(name) == "" {
		return badRequest("namespace and name are required")
	}
	if strings.Contains(namespace, "/") || strings.Contains(name, "/") {
		return badRequest("namespace and name must be single path segments")
	}
	return nil
}

func podReady(pod corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// readyPrimary counts ready Patroni leaders, including the leader of a standby cluster.
func readyPrimary(detail *Detail) (Pod, int) {
	var primary Pod
	count := 0
	for _, pod := range detail.Pods {
		if pod.Role == "master" && pod.Ready {
			primary = pod
			count++
		}
	}
	return primary, count
}
