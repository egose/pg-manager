package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	status, code, message := errorDetails(err)
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func errorDetails(err error) (status int, code, message string) {
	status = http.StatusInternalServerError
	code = "internal_error"
	message = err.Error()
	var requestError *kube.RequestError
	var idempotencyConflict *jobs.IdempotencyConflictError
	var actionInProgress *jobs.ActionInProgressError
	var upstreamError *url.Error
	if errors.As(err, &requestError) {
		status = requestError.Status
		code = requestError.Code
		message = requestError.Error()
	} else if errors.As(err, &idempotencyConflict) {
		status, code = http.StatusConflict, "idempotency_conflict"
	} else if errors.As(err, &actionInProgress) {
		status, code = http.StatusConflict, "action_in_progress"
	} else if errors.Is(err, jobs.ErrIdempotencyKeyTooLong) {
		status, code = http.StatusBadRequest, "invalid_idempotency_key"
	} else if errors.Is(err, jobs.ErrCapacity) {
		status, code = http.StatusServiceUnavailable, "job_capacity_reached"
	} else {
		switch {
		case apierrors.IsNotFound(err):
			status, code = http.StatusNotFound, "not_found"
		case apierrors.IsAlreadyExists(err):
			status, code = http.StatusConflict, "already_exists"
		case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
			status, code = http.StatusForbidden, "forbidden"
		case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
			status, code = http.StatusBadRequest, "invalid_request"
		case apierrors.IsConflict(err):
			status, code = http.StatusConflict, "conflict"
		case apierrors.IsServiceUnavailable(err), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err),
			errors.Is(err, context.DeadlineExceeded), errors.As(err, &upstreamError):
			status, code = http.StatusServiceUnavailable, "upstream_unavailable"
		}
	}
	return status, code, message
}

func decodeJSON(w http.ResponseWriter, r *http.Request, destination any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "request body must contain valid JSON", Cause: err}
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_json", Message: "request body must contain one JSON value"}
	}
	return nil
}

func parseQuery(r *http.Request) (url.Values, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_query", Message: "request query is malformed", Cause: err}
	}
	return query, nil
}

func parseWriteQuery(r *http.Request) (url.Values, bool, error) {
	query, err := parseQuery(r)
	if err != nil {
		return nil, false, err
	}
	dryRun, err := parseDryRun(query)
	return query, dryRun, err
}

func contextSelector(values url.Values) (string, error) {
	if len(values["context"]) > 1 {
		return "", &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_context", Message: "context must be specified at most once"}
	}
	return values.Get("context"), nil
}

func parseDryRun(values url.Values) (bool, error) {
	option, supplied := values["dryRun"]
	if !supplied {
		return false, nil
	}
	if len(option) != 1 || option[0] != "server" {
		return false, &kube.RequestError{Status: http.StatusBadRequest, Code: "invalid_dry_run", Message: "dryRun must be specified once with the value server"}
	}
	return true, nil
}

func urlQueryEscape(value string) string { return url.QueryEscape(value) }
