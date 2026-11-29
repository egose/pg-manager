// Package server provides the HTTP API and server-rendered web UI.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/egose/pg-manager/internal/auth"
	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
	"github.com/egose/pg-manager/internal/metrics"
	"github.com/egose/pg-manager/web"
)

// Options contains the server's dependencies.
type Options struct {
	Auth                   *auth.Manager
	Kubernetes             *kube.Service
	Jobs                   *jobs.Manager
	Metrics                *metrics.Client
	PrometheusQuery        string
	PrometheusClusterQuery string
	Logger                 *slog.Logger
}

// Server is the combined API/UI handler.
type Server struct {
	auth            *auth.Manager
	kubernetes      *kube.Service
	jobs            *jobs.Manager
	metrics         *metrics.Client
	prometheusQuery string
	clusterQuery    *metrics.ClusterQuery
	logger          *slog.Logger
	templates       map[string]*template.Template
	handler         http.Handler
}

type pageData struct {
	Title          string
	Username       string
	CSRF           string
	Context        string
	Contexts       []string
	Error          string
	Notice         string
	Next           string
	Namespace      string
	Warnings       []string
	Clusters       []kube.Summary
	Detail         *kube.Detail
	ResourceJSON   string
	DryRun         bool
	Jobs           []jobs.Job
	Job            *jobs.Job
	PersistentJobs bool
	Samples        []metrics.Sample
	Query          string
	Prometheus     bool
	ClusterMetrics bool
	MetricsTarget  *kube.ClusterRef
	FailoverInput  kube.FailoverPreflightRequest
	FailoverPlan   *kube.FailoverPlan
}

func New(options Options) (*Server, error) {
	if options.Auth == nil || options.Kubernetes == nil || options.Jobs == nil || options.Logger == nil {
		return nil, fmt.Errorf("auth, Kubernetes, jobs, and logger dependencies are required")
	}
	clusterQuery, err := metrics.ParseClusterQuery(options.PrometheusClusterQuery)
	if err != nil {
		return nil, fmt.Errorf("PGMANAGER__PROMETHEUS_CLUSTER_QUERY: %w", err)
	}
	if clusterQuery != nil && options.Metrics == nil {
		return nil, fmt.Errorf("PGMANAGER__PROMETHEUS_CLUSTER_QUERY requires PGMANAGER__PROMETHEUS_URL")
	}
	templates, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	s := &Server{
		auth: options.Auth, kubernetes: options.Kubernetes, jobs: options.Jobs,
		metrics: options.Metrics, prometheusQuery: options.PrometheusQuery, clusterQuery: clusterQuery,
		logger: options.Logger, templates: templates,
	}
	s.routes()
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

func (s *Server) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", s.ready)
	mux.Handle("GET /static/", http.FileServer(http.FS(web.Files)))

	mux.HandleFunc("GET /login", s.loginGet)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.Handle("POST /logout", s.uiPost(s.logout))
	mux.Handle("GET /{$}", s.ui(func(w http.ResponseWriter, r *http.Request, _ auth.Session) {
		http.Redirect(w, r, "/clusters", http.StatusSeeOther)
	}))
	mux.Handle("GET /clusters", s.ui(s.clusterList))
	mux.Handle("GET /clusters/new", s.ui(s.clusterNewGet))
	mux.Handle("POST /clusters/new", s.uiPost(s.clusterNewPost))
	mux.Handle("GET /clusters/{namespace}/{name}", s.ui(s.clusterDetail))
	mux.Handle("GET /clusters/{namespace}/{name}/metrics", s.ui(s.clusterMetricsPage))
	mux.Handle("POST /clusters/{namespace}/{name}/edit", s.uiPost(s.clusterUpdate))
	mux.Handle("POST /clusters/{namespace}/{name}/delete", s.uiPost(s.clusterDelete))
	mux.Handle("POST /clusters/{namespace}/{name}/actions", s.uiPost(s.clusterAction))
	mux.Handle("GET /jobs", s.ui(s.jobList))
	mux.Handle("GET /jobs/{id}", s.ui(s.jobDetail))
	mux.Handle("GET /metrics", s.ui(s.metricsPage))
	mux.Handle("GET /failover", s.ui(s.failoverGet))
	mux.Handle("POST /failover", s.uiPost(s.failoverPost))

	mux.Handle("GET /api/v1/clusters", s.api(s.apiClusterList))
	mux.Handle("POST /api/v1/clusters", s.api(s.apiClusterCreate))
	mux.Handle("GET /api/v1/clusters/{namespace}/{name}", s.api(s.apiClusterGet))
	mux.Handle("PUT /api/v1/clusters/{namespace}/{name}", s.api(s.apiClusterUpdate))
	mux.Handle("DELETE /api/v1/clusters/{namespace}/{name}", s.api(s.apiClusterDelete))
	mux.Handle("POST /api/v1/clusters/{namespace}/{name}/actions", s.api(s.apiClusterAction))
	mux.Handle("GET /api/v1/jobs", s.api(s.apiJobList))
	mux.Handle("GET /api/v1/jobs/{id}", s.api(s.apiJobGet))
	mux.Handle("GET /api/v1/metrics/query", s.api(s.apiMetricsQuery))
	mux.Handle("POST /api/v1/failover/preflight", s.api(s.apiFailoverPreflight))

	s.handler = s.recoverPanic(s.logRequests(s.securityHeaders(mux)))
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.kubernetes.Ready(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) ui(next func(http.ResponseWriter, *http.Request, auth.Session)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.auth.RequestSession(r)
		if !ok {
			http.Redirect(w, r, "/login?next="+urlQueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		next(w, r, session)
	})
}

func (s *Server) uiPost(next func(http.ResponseWriter, *http.Request, auth.Session)) http.Handler {
	return s.ui(func(w http.ResponseWriter, r *http.Request, session auth.Session) {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		if err := r.ParseForm(); err != nil {
			s.renderError(w, r, session, http.StatusBadRequest, "Invalid form submission")
			return
		}
		if !s.auth.ValidCSRF(session, r.Form.Get("csrf_token")) {
			s.renderError(w, r, session, http.StatusForbidden, "The form expired or its CSRF token was invalid")
			return
		}
		next(w, r, session)
	})
}

func (s *Server) api(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.BasicRequest(r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="pg-manager", charset="UTF-8"`)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "valid admin credentials are required"}})
			return
		}
		next(w, r)
	})
}

func (s *Server) submitClusterAction(r *http.Request, values url.Values, request kube.ActionRequest) (jobs.Job, bool, error) {
	if values.Has("dryRun") {
		return jobs.Job{}, false, &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_dry_run", Message: "cluster actions do not support dry-run"}
	}
	selected, err := s.selectContext(values)
	if err != nil {
		return jobs.Job{}, false, err
	}
	namespace, name := r.PathValue("namespace"), r.PathValue("name")
	if err := kube.ValidateAction(namespace, name, request); err != nil {
		return jobs.Job{}, false, err
	}
	if len(r.Header.Values("Idempotency-Key")) > 1 {
		return jobs.Job{}, false, &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_idempotency_key", Message: "Idempotency-Key must be specified at most once"}
	}
	submission := jobs.Submission{
		Action: request.Action, Target: selected.Context() + "/" + namespace + "/" + name, IdempotencyKey: r.Header.Get("Idempotency-Key"),
	}
	if request.Action == kube.ActionSwitchover {
		submission.TargetInstance = request.TargetInstance
	}
	return s.jobs.Start(submission, func(ctx context.Context, report jobs.Reporter) error {
		return selected.ExecuteAction(ctx, namespace, name, request, report)
	})
}

func (s *Server) baseData(title string, session auth.Session) pageData {
	return pageData{
		Title: title, Username: session.Username, CSRF: session.CSRFToken,
		Context: s.kubernetes.Context(), Contexts: s.kubernetes.Contexts(), PersistentJobs: s.jobs.Persistent(),
		ClusterMetrics: s.clusterQuery != nil,
	}
}

func (s *Server) render(w http.ResponseWriter, status int, page string, data pageData) {
	tmpl, ok := s.templates[page]
	if !ok {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var buffer bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buffer, "base", data); err != nil {
		s.logger.Error("render template", "page", page, "error", err)
		http.Error(w, "render template", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buffer.WriteTo(w)
}

func (s *Server) renderError(w http.ResponseWriter, r *http.Request, session auth.Session, status int, message string) {
	data := s.baseData("Error", session)
	data.Error = message
	s.render(w, status, "error.html", data)
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		next.ServeHTTP(w, r)
		s.logger.Info("http request", "method", r.Method, "path", r.URL.Path, "duration", time.Since(started))
	})
}

func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.Error("panic serving request", "path", r.URL.Path, "panic", recovered)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func parseTemplates() (map[string]*template.Template, error) {
	pages := []string{"login.html", "clusters.html", "cluster.html", "cluster_new.html", "jobs.html", "job.html", "metrics.html", "result.html", "error.html", "failover.html"}
	functions := template.FuncMap{
		"formatTime":      func(value time.Time) string { return value.UTC().Format(time.RFC3339) },
		"formatTimestamp": metrics.FormatTimestamp,
		"json":            func(value any) string { encoded, _ := json.MarshalIndent(value, "", "  "); return string(encoded) },
	}
	result := make(map[string]*template.Template, len(pages))
	for _, page := range pages {
		tmpl, err := template.New("base").Funcs(functions).ParseFS(web.Files, "templates/base.html", "templates/"+page)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", page, err)
		}
		result[page] = tmpl
	}
	return result, nil
}
