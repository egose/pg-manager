package server

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
)

func TestClusterTemplateKeepsContextInLinks(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	data := pageData{
		Title: "Clusters", Contexts: []string{"gold", "golddr"},
		Clusters: []kube.Summary{{Context: "gold", Namespace: "database", Name: "payments"}},
	}
	var output bytes.Buffer
	if err := templates["clusters.html"].ExecuteTemplate(&output, "base", data); err != nil {
		t.Fatalf("ExecuteTemplate() error = %v", err)
	}
	if !strings.Contains(output.String(), `/clusters/database/payments?context=gold`) {
		t.Fatalf("cluster link lost its context: %s", output.String())
	}
}

func TestFailoverTemplateShowsExternalGates(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	data := pageData{Title: "Failover", FailoverPlan: &kube.FailoverPlan{
		KubernetesReady: true,
		Checks:          []kube.PreflightCheck{{Name: "source.access", Status: "passed", Message: "ok"}},
		ExternalGates:   []string{"verify-target-replay-freshness"},
		Steps:           []string{"Fence before promotion"},
	}}
	var output bytes.Buffer
	if err := templates["failover.html"].ExecuteTemplate(&output, "base", data); err != nil {
		t.Fatalf("ExecuteTemplate() error = %v", err)
	}
	if !strings.Contains(output.String(), "verify-target-replay-freshness") || !strings.Contains(output.String(), "Fence before promotion") {
		t.Fatalf("failover template omitted safety gates: %s", output.String())
	}
}

func TestRunningJobTemplate(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	data := pageData{Title: "Job", Job: &jobs.Job{
		ID: "job-1", Action: "start", Status: jobs.StatusRunning,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}}
	var output bytes.Buffer
	if err := templates["job.html"].ExecuteTemplate(&output, "base", data); err != nil {
		t.Fatalf("ExecuteTemplate() error = %v", err)
	}
	if !strings.Contains(output.String(), `http-equiv="refresh"`) {
		t.Fatal("running job page does not refresh")
	}
}
