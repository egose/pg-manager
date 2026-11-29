package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/egose/pg-manager/internal/auth"
	"github.com/egose/pg-manager/internal/kube"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const exampleCluster = `{
  "apiVersion": "postgres-operator.crunchydata.com/v1beta1",
  "kind": "PostgresCluster",
  "metadata": {
    "name": "example",
    "namespace": "database"
  },
  "spec": {
    "postgresVersion": 16,
    "instances": [
      {
        "name": "instance1",
        "replicas": 1,
        "dataVolumeClaimSpec": {
          "accessModes": ["ReadWriteOnce"],
          "resources": {"requests": {"storage": "1Gi"}}
        }
      }
    ]
  }
}`

func (s *Server) loginGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth.RequestSession(r); ok {
		http.Redirect(w, r, "/clusters", http.StatusSeeOther)
		return
	}
	data := pageData{Title: "Sign in", Next: auth.SafeNext(r.URL.Query().Get("next"))}
	s.render(w, http.StatusOK, "login.html", data)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		s.render(w, http.StatusBadRequest, "login.html", pageData{Title: "Sign in", Error: "Invalid form submission"})
		return
	}
	if !s.auth.ValidCredentials(r.Form.Get("username"), r.Form.Get("password")) {
		s.render(w, http.StatusUnauthorized, "login.html", pageData{Title: "Sign in", Next: auth.SafeNext(r.Form.Get("next")), Error: "Invalid username or password"})
		return
	}
	cookie, _, err := s.auth.CreateSession()
	if err != nil {
		http.Error(w, "create session", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, auth.SafeNext(r.Form.Get("next")), http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ auth.Session) {
	http.SetCookie(w, s.auth.ClearSession())
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) clusterList(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData("PostgresClusters", session)
	data.Namespace = r.URL.Query().Get("namespace")
	data.Context = r.URL.Query().Get("context")
	result, err := s.listClusters(r)
	if err != nil {
		status, _, message := errorDetails(err)
		data.Error = message
		s.render(w, status, "clusters.html", data)
		return
	}
	data.Clusters = result.Clusters
	data.Warnings = result.Warnings
	s.render(w, http.StatusOK, "clusters.html", data)
}

func (s *Server) clusterNewGet(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData("Create PostgresCluster", session)
	data.ResourceJSON = exampleCluster
	query, err := parseQuery(r)
	if err == nil {
		var requested string
		requested, err = contextSelector(query)
		if err == nil && requested != "" {
			data.Context = requested
			_, err = s.kubernetes.ForContext(requested)
		}
	}
	if err != nil {
		status, _, message := errorDetails(err)
		data.Error = message
		s.render(w, status, "cluster_new.html", data)
		return
	}
	s.render(w, http.StatusOK, "cluster_new.html", data)
}

func (s *Server) clusterNewPost(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData("Create PostgresCluster", session)
	data.ResourceJSON = r.Form.Get("resource")
	data.DryRun = r.Form.Has("dryRun")
	selected, err := s.selectContext(r.Form)
	if err != nil {
		data.Error = err.Error()
		s.render(w, http.StatusBadRequest, "cluster_new.html", data)
		return
	}
	data.Context = selected.Context()
	dryRun, err := parseDryRun(r.Form)
	if err != nil {
		data.Error = err.Error()
		s.render(w, http.StatusBadRequest, "cluster_new.html", data)
		return
	}
	resource := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(data.ResourceJSON), &resource.Object); err != nil {
		data.Error = "Invalid JSON: " + err.Error()
		s.render(w, http.StatusBadRequest, "cluster_new.html", data)
		return
	}
	created, err := selected.Create(r.Context(), resource, dryRun)
	if err != nil {
		status, _, message := errorDetails(err)
		data.Error = message
		s.render(w, status, "cluster_new.html", data)
		return
	}
	if dryRun {
		s.renderResult(w, session, "Server-side dry-run succeeded", created)
		return
	}
	http.Redirect(w, r, clusterPath(selected.Context(), created.GetNamespace(), created.GetName()), http.StatusSeeOther)
}

func (s *Server) clusterDetail(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData(r.PathValue("name"), session)
	selected, err := s.requestContext(r)
	if err != nil {
		data.Error = err.Error()
		s.render(w, http.StatusBadRequest, "error.html", data)
		return
	}
	data.Context = selected.Context()
	detail, err := selected.Get(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		status, _, message := errorDetails(err)
		data.Error = message
		s.render(w, status, "error.html", data)
		return
	}
	data.Detail = detail
	encoded, _ := json.MarshalIndent(detail.Resource.Object, "", "  ")
	data.ResourceJSON = string(encoded)
	s.render(w, http.StatusOK, "cluster.html", data)
}

func (s *Server) clusterUpdate(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData("Update PostgresCluster", session)
	data.ResourceJSON = r.Form.Get("resource")
	data.DryRun = r.Form.Has("dryRun")
	selected, err := s.selectContext(r.Form)
	if err != nil {
		status, _, message := errorDetails(err)
		s.renderError(w, r, session, status, message)
		return
	}
	namespace, name := r.PathValue("namespace"), r.PathValue("name")
	data.Context = selected.Context()
	data.Detail = &kube.Detail{Summary: kube.Summary{Context: data.Context, Namespace: namespace, Name: name}}
	dryRun, err := parseDryRun(r.Form)
	if err != nil {
		data.Error = err.Error()
		s.render(w, http.StatusBadRequest, "cluster.html", data)
		return
	}
	resource := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(data.ResourceJSON), &resource.Object); err != nil {
		data.Error = "Invalid JSON: " + err.Error()
		s.render(w, http.StatusBadRequest, "cluster.html", data)
		return
	}
	updated, err := selected.Update(r.Context(), namespace, name, resource, dryRun)
	if err != nil {
		status, _, message := errorDetails(err)
		data.Error = message
		s.render(w, status, "cluster.html", data)
		return
	}
	if dryRun {
		s.renderResult(w, session, "Server-side dry-run succeeded", updated)
		return
	}
	http.Redirect(w, r, clusterPath(selected.Context(), namespace, name), http.StatusSeeOther)
}

func (s *Server) clusterDelete(w http.ResponseWriter, r *http.Request, session auth.Session) {
	dryRun, err := parseDryRun(r.Form)
	if err != nil {
		s.renderError(w, r, session, http.StatusBadRequest, err.Error())
		return
	}
	selected, err := s.selectContext(r.Form)
	if err != nil {
		status, _, message := errorDetails(err)
		s.renderError(w, r, session, status, message)
		return
	}
	namespace, name := r.PathValue("namespace"), r.PathValue("name")
	if err := selected.Delete(r.Context(), namespace, name, r.Form.Get("confirm"), dryRun); err != nil {
		status, _, message := errorDetails(err)
		s.renderError(w, r, session, status, message)
		return
	}
	if dryRun {
		s.renderResult(w, session, "Server-side delete dry-run succeeded; the resource was not deleted", map[string]any{
			"context": selected.Context(), "namespace": namespace, "name": name, "dryRun": true,
		})
		return
	}
	http.Redirect(w, r, "/clusters?context="+url.QueryEscape(selected.Context()), http.StatusSeeOther)
}

func (s *Server) clusterAction(w http.ResponseWriter, r *http.Request, session auth.Session) {
	request := kube.ActionRequest{
		Action: r.Form.Get("action"), Confirm: r.Form.Get("confirm"),
		TargetInstance: r.Form.Get("targetInstance"), OldPrimaryFenced: r.Form.Get("oldPrimaryFenced") == "true",
	}
	job, _, err := s.submitClusterAction(r, r.Form, request)
	if err != nil {
		status, _, message := errorDetails(err)
		s.renderError(w, r, session, status, message)
		return
	}
	http.Redirect(w, r, "/jobs/"+job.ID, http.StatusSeeOther)
}

func (s *Server) jobList(w http.ResponseWriter, _ *http.Request, session auth.Session) {
	data := s.baseData("Action jobs", session)
	data.Jobs = s.jobs.List()
	s.render(w, http.StatusOK, "jobs.html", data)
}

func (s *Server) jobDetail(w http.ResponseWriter, r *http.Request, session auth.Session) {
	job, ok := s.jobs.Get(r.PathValue("id"))
	data := s.baseData("Action job", session)
	if !ok {
		data.Error = "Job not found. In-memory jobs disappear on restart; persistent history is limited to the configured retention window."
		s.render(w, http.StatusNotFound, "error.html", data)
		return
	}
	data.Job = &job
	s.render(w, http.StatusOK, "job.html", data)
}

func (s *Server) failoverGet(w http.ResponseWriter, _ *http.Request, session auth.Session) {
	data := s.baseData("Planned cross-cluster transition preflight", session)
	contexts := s.kubernetes.Contexts()
	if len(contexts) > 0 {
		data.FailoverInput.Source.Context = contexts[0]
	}
	if len(contexts) > 1 {
		data.FailoverInput.Target.Context = contexts[1]
	}
	s.render(w, http.StatusOK, "failover.html", data)
}

func (s *Server) failoverPost(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData("Planned cross-cluster transition preflight", session)
	data.FailoverInput = kube.FailoverPreflightRequest{
		Source: kube.ClusterRef{Context: r.Form.Get("source_context"), Namespace: r.Form.Get("source_namespace"), Name: r.Form.Get("source_name")},
		Target: kube.ClusterRef{Context: r.Form.Get("target_context"), Namespace: r.Form.Get("target_namespace"), Name: r.Form.Get("target_name")},
	}
	plan, err := s.kubernetes.PreflightFailover(r.Context(), data.FailoverInput)
	if err != nil {
		status, _, message := errorDetails(err)
		data.Error = message
		s.render(w, status, "failover.html", data)
		return
	}
	data.FailoverPlan = plan
	s.render(w, http.StatusOK, "failover.html", data)
}

func (s *Server) metricsPage(w http.ResponseWriter, r *http.Request, session auth.Session) {
	data := s.baseData("Database metrics", session)
	data.Prometheus = s.metrics != nil
	data.Query = r.URL.Query().Get("query")
	if data.Query == "" {
		data.Query = s.prometheusQuery
	}
	s.renderMetricsPage(w, r.Context(), data)
}

func (s *Server) clusterMetricsPage(w http.ResponseWriter, r *http.Request, session auth.Session) {
	if s.clusterQuery == nil {
		s.renderError(w, r, session, http.StatusServiceUnavailable, "Cluster metrics are not configured")
		return
	}
	selected, err := s.requestContext(r)
	if err != nil {
		status, _, message := errorDetails(err)
		s.renderError(w, r, session, status, message)
		return
	}
	detail, err := selected.Get(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		status, _, message := errorDetails(err)
		s.renderError(w, r, session, status, message)
		return
	}
	summary := detail.Summary
	data := s.baseData("Database metrics for "+summary.Name, session)
	data.Context = summary.Context
	data.MetricsTarget = &kube.ClusterRef{Context: summary.Context, Namespace: summary.Namespace, Name: summary.Name}
	data.Prometheus = true
	data.Query = s.clusterQuery.ForCluster(summary.Context, summary.Namespace, summary.Name)
	s.renderMetricsPage(w, r.Context(), data)
}

func (s *Server) renderMetricsPage(w http.ResponseWriter, ctx context.Context, data pageData) {
	status := http.StatusOK
	if data.Prometheus {
		samples, err := s.metrics.Query(ctx, data.Query)
		if err != nil {
			status, _, data.Error = errorDetails(err)
		} else {
			data.Samples = samples
		}
	}
	s.render(w, status, "metrics.html", data)
}

func (s *Server) renderResult(w http.ResponseWriter, session auth.Session, notice string, value any) {
	data := s.baseData("Operation result", session)
	data.Notice = notice
	encoded, _ := json.MarshalIndent(value, "", "  ")
	data.ResourceJSON = string(encoded)
	s.render(w, http.StatusOK, "result.html", data)
}

func clusterPath(contextName, namespace, name string) string {
	path := fmt.Sprintf("/clusters/%s/%s", namespace, name)
	if contextName != "" {
		path += "?context=" + url.QueryEscape(contextName)
	}
	return path
}
