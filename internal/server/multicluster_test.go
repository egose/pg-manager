package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egose/pg-manager/internal/auth"
	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
	"github.com/egose/pg-manager/internal/metrics"
	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestMultiContextAPI(t *testing.T) {
	handler := newMultiContextServer(t)
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
	request.SetBasicAuth("admin", "correct-password")
	handler.ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "payments") || !strings.Contains(body, "payments-dr") || !strings.Contains(body, "golddr") {
		t.Fatalf("cross-context list = %d %s", response.Code, body)
	}

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/api/v1/clusters/database/payments", nil)
	request.SetBasicAuth("admin", "correct-password")
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "context is required") {
		t.Fatalf("ambiguous get = %d %s", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/api/v1/clusters/database/payments?context=gold", nil)
	request.SetBasicAuth("admin", "correct-password")
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"context":"gold"`) {
		t.Fatalf("selected get = %d %s", response.Code, response.Body.String())
	}
}

func TestFailoverPreflightAPI(t *testing.T) {
	handler := newMultiContextServer(t)
	body := strings.NewReader(`{"source":{"context":"gold","namespace":"database","name":"payments"},"target":{"context":"golddr","namespace":"database","name":"payments-dr"}}`)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/failover/preflight", body)
	request.Header.Set("Content-Type", "application/json")
	request.SetBasicAuth("admin", "correct-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "verify-target-replay-freshness") || !strings.Contains(response.Body.String(), `"kubernetesReady":false`) {
		t.Fatalf("failover preflight = %d %s", response.Code, response.Body.String())
	}
}

func TestInventoryDistinguishesTotalFailureFromEmptySuccess(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		sourceError error
		allowTarget bool
		status      int
		want        string
	}{
		{"all denied", nil, false, http.StatusForbidden, `"code":"cluster_inventory_unavailable"`},
		{"mixed outage and denial", apierrors.NewServiceUnavailable("unavailable"), false, http.StatusServiceUnavailable, `"code":"cluster_inventory_unavailable"`},
		{"one empty successful list", nil, true, http.StatusOK, `"clusters":[]`},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			handler := newMultiContextServer(t)
			source := newServerContextClient("gold", "payments")
			target := newServerContextClient("golddr", "payments-dr")
			source.Kubernetes.(*kubernetesfake.Clientset).PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
				review := action.(k8stesting.CreateAction).GetObject()
				return true, review, scenario.sourceError
			})
			if !scenario.allowTarget {
				target.Kubernetes.(*kubernetesfake.Clientset).PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
					return true, action.(k8stesting.CreateAction).GetObject(), nil
				})
			}
			handler.kubernetes = kube.NewService(source, target)
			request := httptest.NewRequest(http.MethodGet, "/api/v1/clusters?namespace=empty", nil)
			request.SetBasicAuth("admin", "correct-password")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			body := response.Body.String()
			if response.Code != scenario.status || !strings.Contains(body, scenario.want) || !strings.Contains(body, "gold:") {
				t.Fatalf("inventory: HTTP %d %s", response.Code, body)
			}
			if scenario.allowTarget && !strings.Contains(body, `"warnings"`) {
				t.Fatal("successful list omitted the context warning")
			}
		})
	}
}

func TestClusterMetricsUsesTheSelectedContextAndCluster(t *testing.T) {
	const scopedQuery = `pg_up{kube_context={{context}},namespace={{namespace}},postgrescluster={{name}}}`
	const expectedQuery = `pg_up{kube_context="golddr",namespace="database",postgrescluster="payments"}`
	queries := make(chan string, 1)
	prometheus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case queries <- r.URL.Query().Get("query"):
		default:
			t.Error("unexpected extra Prometheus query")
		}
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	}))
	t.Cleanup(prometheus.Close)
	jobManager := jobs.NewManager(time.Second)
	t.Cleanup(func() { _ = jobManager.Close() })
	handler, err := New(Options{
		Auth: auth.NewManager("admin", "correct-password", "a-test-secret-that-is-at-least-32-characters", false),
		Kubernetes: kube.NewService(
			newServerContextClient("gold", "payments"),
			newServerContextClient("golddr", "payments"),
		),
		Jobs: jobManager, Metrics: metrics.NewClient(prometheus.URL), PrometheusClusterQuery: scopedQuery,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	cookie, _, err := handler.auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path   string
		status int
		want   string
	}{
		{"/clusters/database/payments?context=golddr", http.StatusOK, "/clusters/database/payments/metrics?context=golddr"},
		{"/clusters/database/payments/metrics", http.StatusBadRequest, "context is required"},
		{"/clusters/database/payments/metrics?context=golddr&query=pg_up", http.StatusOK, "golddr / database / payments"},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.status || !strings.Contains(response.Body.String(), test.want) {
			t.Fatalf("metrics view %s: HTTP %d %s", test.path, response.Code, response.Body.String())
		}
	}
	select {
	case query := <-queries:
		if query != expectedQuery {
			t.Fatalf("cluster query = %q, want %q", query, expectedQuery)
		}
	default:
		t.Fatal("cluster metrics never queried Prometheus")
	}
}

func newMultiContextServer(t *testing.T) *Server {
	t.Helper()
	service := kube.NewService(
		newServerContextClient("gold", "payments"),
		newServerContextClient("golddr", "payments-dr"),
	)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler, err := New(Options{
		Auth:       auth.NewManager("admin", "correct-password", "a-test-secret-that-is-at-least-32-characters", false),
		Kubernetes: service, Jobs: jobs.NewManager(time.Second), PrometheusQuery: "pg_up", Logger: logger,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = handler.jobs.Close() })
	return handler
}

func newServerContextClient(contextName, resourceName string) *kube.Client {
	resource := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgres-operator.crunchydata.com/v1beta1", "kind": "PostgresCluster",
		"metadata": map[string]any{"name": resourceName, "namespace": "database", "generation": int64(1)},
		"status":   map[string]any{"observedGeneration": int64(1)},
	}}
	gvr := schema.GroupVersionResource{Group: "postgres-operator.crunchydata.com", Version: "v1beta1", Resource: "postgresclusters"}
	dynamicClient := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "PostgresClusterList"}, resource)
	kubernetesClient := kubernetesfake.NewSimpleClientset()
	kubernetesClient.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		review.Status.Allowed = true
		return true, review, nil
	})
	return &kube.Client{Dynamic: dynamicClient, Kubernetes: kubernetesClient, Context: contextName}
}
