package server

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func (s *Server) requestContext(r *http.Request) (*kube.Service, error) {
	query, err := parseQuery(r)
	if err != nil {
		return nil, err
	}
	return s.selectContext(query)
}

func (s *Server) selectContext(values url.Values) (*kube.Service, error) {
	requested, err := contextSelector(values)
	if err != nil {
		return nil, err
	}
	return s.kubernetes.ForContext(requested)
}

func (s *Server) listClusters(r *http.Request) (kube.ListResult, error) {
	query, err := parseQuery(r)
	if err != nil {
		return kube.ListResult{}, err
	}
	requested, err := contextSelector(query)
	if err != nil {
		return kube.ListResult{}, err
	}
	namespace := query.Get("namespace")
	if requested == "" {
		return s.kubernetes.ListAll(r.Context(), namespace)
	}
	selected, err := s.kubernetes.ForContext(requested)
	if err != nil {
		return kube.ListResult{}, err
	}
	clusters, err := selected.List(r.Context(), namespace)
	if err != nil {
		return kube.ListResult{}, err
	}
	return kube.ListResult{Contexts: []string{requested}, Clusters: clusters}, nil
}

func (s *Server) apiClusterList(w http.ResponseWriter, r *http.Request) {
	result, err := s.listClusters(r)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) apiClusterGet(w http.ResponseWriter, r *http.Request) {
	selected, err := s.requestContext(r)
	if err != nil {
		writeError(w, err)
		return
	}
	detail, err := selected.Get(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) apiClusterCreate(w http.ResponseWriter, r *http.Request) {
	query, dryRun, err := parseWriteQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	selected, err := s.selectContext(query)
	if err != nil {
		writeError(w, err)
		return
	}
	resource := &unstructured.Unstructured{}
	if err := decodeJSON(w, r, &resource.Object); err != nil {
		writeError(w, err)
		return
	}
	created, err := selected.Create(r.Context(), resource, dryRun)
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusCreated
	if dryRun {
		status = http.StatusOK
	}
	writeJSON(w, status, created)
}

func (s *Server) apiClusterUpdate(w http.ResponseWriter, r *http.Request) {
	query, dryRun, err := parseWriteQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	selected, err := s.selectContext(query)
	if err != nil {
		writeError(w, err)
		return
	}
	resource := &unstructured.Unstructured{}
	if err := decodeJSON(w, r, &resource.Object); err != nil {
		writeError(w, err)
		return
	}
	updated, err := selected.Update(r.Context(), r.PathValue("namespace"), r.PathValue("name"), resource, dryRun)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) apiClusterDelete(w http.ResponseWriter, r *http.Request) {
	query, dryRun, err := parseWriteQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	selected, err := s.selectContext(query)
	if err != nil {
		writeError(w, err)
		return
	}
	confirmation := query.Get("confirm")
	if confirmation == "" {
		confirmation = r.Header.Get("X-Confirm-Name")
	}
	if err := selected.Delete(r.Context(), r.PathValue("namespace"), r.PathValue("name"), confirmation, dryRun); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": !dryRun, "dryRun": dryRun})
}

func (s *Server) apiClusterAction(w http.ResponseWriter, r *http.Request) {
	query, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var request kube.ActionRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	job, created, err := s.submitClusterAction(r, query, request)
	if err != nil {
		var inProgress *jobs.ActionInProgressError
		if errors.As(err, &inProgress) {
			w.Header().Set("Location", "/api/v1/jobs/"+inProgress.JobID)
		}
		writeError(w, err)
		return
	}
	status := http.StatusAccepted
	if !created {
		status = http.StatusOK
	}
	w.Header().Set("Location", "/api/v1/jobs/"+job.ID)
	writeJSON(w, status, job)
}

func (s *Server) apiJobList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"jobs": s.jobs.List()})
}

func (s *Server) apiJobGet(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobs.Get(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found", "message": "job not found"}})
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) apiFailoverPreflight(w http.ResponseWriter, r *http.Request) {
	var request kube.FailoverPreflightRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, err)
		return
	}
	plan, err := s.kubernetes.PreflightFailover(r.Context(), request)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) apiMetricsQuery(w http.ResponseWriter, r *http.Request) {
	if s.metrics == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "metrics_not_configured", "message": "PGMANAGER__PROMETHEUS_URL is not configured"}})
		return
	}
	query := r.URL.Query().Get("query")
	if query == "" {
		query = s.prometheusQuery
	}
	samples, err := s.metrics.Query(r.Context(), query)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": query, "samples": samples})
}
