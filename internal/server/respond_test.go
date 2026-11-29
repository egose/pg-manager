package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/egose/pg-manager/internal/jobs"
)

func TestWriteErrorMapsIdempotencyConflict(t *testing.T) {
	response := httptest.NewRecorder()
	writeError(response, &jobs.IdempotencyConflictError{Key: "request-1"})
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "idempotency_conflict") {
		t.Fatalf("writeError() = %d %s", response.Code, response.Body.String())
	}
}
