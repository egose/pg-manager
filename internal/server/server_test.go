package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/egose/pg-manager/internal/auth"
	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubernetesfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestHealthAuthenticationLoginAndClusterPages(t *testing.T) {
	handler, _ := newTestServer(t)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d", response.Code)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/clusters", nil))
	if response.Code != http.StatusSeeOther || !strings.HasPrefix(response.Header().Get("Location"), "/login") {
		t.Fatalf("unauthenticated UI response = %d %q", response.Code, response.Header().Get("Location"))
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated API status = %d", response.Code)
	}

	response = httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
	request.SetBasicAuth("admin", "correct-password")
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "example") {
		t.Fatalf("authenticated API response = %d %s", response.Code, response.Body.String())
	}

	form := url.Values{"username": {"admin"}, "password": {"correct-password"}, "next": {"/clusters"}}
	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || len(response.Result().Cookies()) != 1 {
		t.Fatalf("POST /login response = %d, cookies = %v", response.Code, response.Result().Cookies())
	}
	cookie := response.Result().Cookies()[0]

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/clusters", nil)
	request.AddCookie(cookie)
	handler.ServeHTTP(response, request)
	body, _ := io.ReadAll(response.Body)
	if response.Code != http.StatusOK || !strings.Contains(string(body), "example") {
		t.Fatalf("authenticated UI response = %d %s", response.Code, body)
	}

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodGet, "/clusters/database/example", nil)
	request.AddCookie(cookie)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Promote standby") {
		t.Fatalf("cluster detail response = %d %s", response.Code, response.Body.String())
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/static/style.css", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "site-header") {
		t.Fatalf("static asset response = %d", response.Code)
	}
}

func TestAPIDeleteRequiresConfirmation(t *testing.T) {
	handler, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/clusters/database/example", nil)
	request.SetBasicAuth("admin", "correct-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "confirmation") {
		t.Fatalf("DELETE response = %d %s", response.Code, response.Body.String())
	}
}

func TestAPIClusterWriteDryRun(t *testing.T) {
	const example = `{"apiVersion":"postgres-operator.crunchydata.com/v1beta1","kind":"PostgresCluster","metadata":{"namespace":"database","name":"example","resourceVersion":"1"},"spec":{"postgresVersion":16}}`
	const newCluster = `{"apiVersion":"postgres-operator.crunchydata.com/v1beta1","kind":"PostgresCluster","metadata":{"namespace":"database","name":"new"},"spec":{"postgresVersion":16}}`
	for _, operation := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/clusters?", newCluster},
		{http.MethodPut, "/api/v1/clusters/database/example?", example},
		{http.MethodDelete, "/api/v1/clusters/database/example?confirm=example&", ""},
	} {
		t.Run(operation.method, func(t *testing.T) {
			for _, query := range []string{"dryRun", "dryRun=Server", "dryRun=server&dryRun=server", "dryRun=%zz", "context=test&context=test", "dryRun=server"} {
				t.Run(query, func(t *testing.T) {
					handler, dynamicClient := newTestServer(t)
					request := httptest.NewRequest(operation.method, operation.path+query, strings.NewReader(operation.body))
					request.SetBasicAuth("admin", "correct-password")
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					actions := dynamicClient.Actions()
					if query != "dryRun=server" {
						if response.Code != http.StatusBadRequest || len(actions) != 0 {
							t.Fatalf("invalid dry run: HTTP %d, Kubernetes requests: %v", response.Code, actions)
						}
						return
					}
					if response.Code != http.StatusOK || len(actions) == 0 {
						t.Fatalf("server dry run: HTTP %d %s", response.Code, response.Body.String())
					}
					var options []string
					switch action := actions[len(actions)-1].(type) {
					case k8stesting.CreateActionImpl:
						options = action.GetCreateOptions().DryRun
					case k8stesting.UpdateActionImpl:
						options = action.GetUpdateOptions().DryRun
					case k8stesting.DeleteActionImpl:
						options = action.GetDeleteOptions().DryRun
					}
					if len(options) != 1 || options[0] != metav1.DryRunAll {
						t.Fatalf("Kubernetes dry-run options = %v", options)
					}
				})
			}
		})
	}
}

func TestUIClusterWritesRejectDuplicateDryRun(t *testing.T) {
	for _, path := range []string{"/clusters/new", "/clusters/database/example/edit", "/clusters/database/example/delete"} {
		t.Run(path, func(t *testing.T) {
			handler, dynamicClient := newTestServer(t)
			cookie, session, err := handler.auth.CreateSession()
			if err != nil {
				t.Fatal(err)
			}
			form := url.Values{"csrf_token": {session.CSRFToken}, "confirm": {"example"}, "dryRun": {"server", "Server"}}
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "dryRun must be specified once") || len(dynamicClient.Actions()) != 0 {
				t.Fatalf("UI dry run: HTTP %d, Kubernetes requests: %v", response.Code, dynamicClient.Actions())
			}
			if !strings.HasSuffix(path, "/delete") && !strings.Contains(response.Body.String(), `name="dryRun" value="server" checked`) {
				t.Fatal("form lost the user's dry-run selection after validation failed")
			}
		})
	}
}

func TestInvalidActionsAreRejectedBeforeJobCreation(t *testing.T) {
	handler, dynamicClient := newTestServer(t)
	for _, body := range []string{`{}`, `{"action":"unknown"}`, `{"action":"shutdown"}`, `{"action":"promote-standby","confirm":"example"}`} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/database/example/actions", strings.NewReader(body))
		request.SetBasicAuth("admin", "correct-password")
		request.Header.Set("Idempotency-Key", "test-key")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_request") {
			t.Fatalf("action %s: HTTP %d %s", body, response.Code, response.Body.String())
		}
	}
	cookie, session, err := handler.auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"csrf_token": {session.CSRFToken}, "action": {"promote-standby"}, "confirm": {"example"}}
	request := httptest.NewRequest(http.MethodPost, "/clusters/database/example/actions", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "oldPrimaryFenced=true") {
		t.Fatalf("UI promotion: HTTP %d %s", response.Code, response.Body.String())
	}
	if len(handler.jobs.List()) != 0 || len(dynamicClient.Actions()) != 0 {
		t.Fatal("invalid action created a job or reached Kubernetes")
	}

	submitStart := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/database/example/actions", strings.NewReader(`{"action":"start"}`))
		request.SetBasicAuth("admin", "correct-password")
		request.Header.Set("Idempotency-Key", "test-key")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	first, replay := submitStart(), submitStart()
	if first.Code != http.StatusAccepted || replay.Code != http.StatusOK || first.Header().Get("Location") != replay.Header().Get("Location") || len(handler.jobs.List()) != 1 {
		t.Fatalf("valid action replay: first HTTP %d, replay HTTP %d", first.Code, replay.Code)
	}
}

func TestActionRoutesRejectDryRunAndAmbiguousContextBeforeSubmission(t *testing.T) {
	handler, dynamicClient := newTestServer(t)
	cookie, session, err := handler.auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ query, body string }{
		{"?dryRun=server", `{"action":"start"}`},
		{"?dryRun=%zz", `{"action":"start"}`},
		{"?context=test&context=test", `{"action":"start"}`},
		{"", `{"action":"start","dryRun":"server"}`},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/database/example/actions"+test.query, strings.NewReader(test.body))
		request.SetBasicAuth("admin", "correct-password")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("API action %s %s: HTTP %d %s", test.query, test.body, response.Code, response.Body.String())
		}
	}
	for _, parameter := range []string{"dryRun", "context"} {
		form := url.Values{"csrf_token": {session.CSRFToken}, "action": {"start"}, parameter: {"server"}}
		request := httptest.NewRequest(http.MethodPost, "/clusters/database/example/actions?context=test", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("UI action with %s: HTTP %d %s", parameter, response.Code, response.Body.String())
		}
	}
	for _, keys := range [][]string{{"first", "second"}, {strings.Repeat("x", 257)}} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/database/example/actions", strings.NewReader(`{"action":"start"}`))
		request.SetBasicAuth("admin", "correct-password")
		for _, key := range keys {
			request.Header.Add("Idempotency-Key", key)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_idempotency_key") {
			t.Fatalf("action with invalid key: HTTP %d %s", response.Code, response.Body.String())
		}
	}
	if len(handler.jobs.List()) != 0 || len(dynamicClient.Actions()) != 0 {
		t.Fatal("rejected action created a job or reached Kubernetes")
	}
}

func TestActionConflictReturnsRunningJobLocation(t *testing.T) {
	handler, dynamicClient := newTestServer(t)
	release := make(chan struct{})
	defer close(release)
	started, _, err := handler.jobs.Start(jobs.Submission{Action: "shutdown", Target: "test/database/example"}, func(context.Context, jobs.Reporter) error {
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/database/example/actions", strings.NewReader(`{"action":"start"}`))
	request.SetBasicAuth("admin", "correct-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict || response.Header().Get("Location") != "/api/v1/jobs/"+started.ID || !strings.Contains(response.Body.String(), "action_in_progress") {
		t.Fatalf("concurrent action: HTTP %d %s", response.Code, response.Body.String())
	}
	if len(dynamicClient.Actions()) != 0 || len(handler.jobs.List()) != 1 {
		t.Fatal("conflicting request reached Kubernetes or created a job")
	}
}

func TestActionReplayRejectsChangedSwitchoverReplica(t *testing.T) {
	handler, _ := newTestServer(t)
	var jobLocation string
	for _, test := range []struct {
		replica string
		status  int
	}{
		{"replica-a", http.StatusAccepted},
		{"replica-a", http.StatusOK},
		{"replica-b", http.StatusConflict},
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/clusters/database/example/actions", strings.NewReader(`{"action":"switchover","targetInstance":"`+test.replica+`"}`))
		request.SetBasicAuth("admin", "correct-password")
		request.Header.Set("Idempotency-Key", "switchover-1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.status || len(handler.jobs.List()) != 1 {
			t.Fatalf("switchover for %s: HTTP %d %s", test.replica, response.Code, response.Body.String())
		}
		switch test.status {
		case http.StatusAccepted:
			jobLocation = response.Header().Get("Location")
		case http.StatusOK:
			if jobLocation == "" || response.Header().Get("Location") != jobLocation {
				t.Fatalf("replayed switchover location = %s", response.Header().Get("Location"))
			}
		case http.StatusConflict:
			if !strings.Contains(response.Body.String(), "idempotency_conflict") {
				t.Fatalf("changed switchover replay = %s", response.Body.String())
			}
		}
	}
}

func TestUIClusterReadPreservesUpstreamErrorStatus(t *testing.T) {
	for _, test := range []struct {
		status int
		err    error
	}{
		{http.StatusForbidden, apierrors.NewForbidden(schema.GroupResource{Resource: "postgresclusters"}, "example", errors.New("denied"))},
		{http.StatusServiceUnavailable, apierrors.NewServiceUnavailable("try again later")},
	} {
		handler, dynamicClient := newTestServer(t)
		dynamicClient.PrependReactor("get", "postgresclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, test.err
		})
		cookie, _, err := handler.auth.CreateSession()
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, "/clusters/database/example", nil)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.status {
			t.Fatalf("read error %v: HTTP %d, want %d", test.err, response.Code, test.status)
		}
	}
}

func TestUIDeleteDryRunRendersSuccess(t *testing.T) {
	handler, dynamicClient := newTestServer(t)
	dynamicClient.PrependReactor("delete", "postgresclusters", func(action k8stesting.Action) (bool, runtime.Object, error) {
		options := action.(k8stesting.DeleteActionImpl).GetDeleteOptions().DryRun
		if len(options) != 1 || options[0] != metav1.DryRunAll {
			t.Fatalf("delete options = %v", options)
		}
		return true, nil, nil
	})
	cookie, session, err := handler.auth.CreateSession()
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"csrf_token": {session.CSRFToken}, "confirm": {"example"}, "dryRun": {"server"}}
	request := httptest.NewRequest(http.MethodPost, "/clusters/database/example/delete?context=test", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Server-side delete dry-run succeeded") || len(dynamicClient.Actions()) != 1 {
		t.Fatalf("delete dry-run: HTTP %d %s", response.Code, response.Body.String())
	}
}

func newTestServer(t *testing.T) (*Server, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	resource := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgres-operator.crunchydata.com/v1beta1", "kind": "PostgresCluster",
		"metadata": map[string]any{"name": "example", "namespace": "database", "generation": int64(1), "resourceVersion": "1"},
		"spec":     map[string]any{"postgresVersion": int64(16)},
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
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler, err := New(Options{
		Auth:       auth.NewManager("admin", "correct-password", "a-test-secret-that-is-at-least-32-characters", false),
		Kubernetes: kube.NewService(&kube.Client{Dynamic: dynamicClient, Kubernetes: kubernetesClient, Context: "test"}),
		Jobs:       jobs.NewManager(time.Second), PrometheusQuery: "pg_up", Logger: logger,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = handler.jobs.Close() })
	return handler, dynamicClient
}
