package kube

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestLoadAppliesKubernetesTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		time.Sleep(500 * time.Millisecond)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "config")
	contents := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
  - name: stalled
    cluster: {server: %q}
contexts:
  - name: stalled
    context: {cluster: stalled, user: stalled}
current-context: stalled
users:
  - name: stalled
    user: {token: stalled}
`, server.URL)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := Load(LoadOptions{Kubeconfig: path, Timeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = client.Kubernetes.Discovery().ServerVersion()
	if err == nil {
		t.Fatal("expected the stalled API request to time out")
	}
	if elapsed := time.Since(started); elapsed > 400*time.Millisecond {
		t.Fatalf("request timeout took %s", elapsed)
	}
}

func TestLoadAllSelectsExplicitContexts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	contents := `apiVersion: v1
kind: Config
clusters:
  - name: one
    cluster: {server: "http://127.0.0.1:65534"}
  - name: two
    cluster: {server: "http://127.0.0.1:65535"}
contexts:
  - name: gold
    context: {cluster: one, user: one}
  - name: golddr
    context: {cluster: two, user: two}
users:
  - name: one
    user: {token: one}
  - name: two
    user: {token: two}
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	clients, err := LoadAll(LoadOptions{Kubeconfig: path, Contexts: []string{"gold", "golddr"}})
	if err != nil {
		t.Fatalf("LoadAll() error = %v", err)
	}
	if len(clients) != 2 || clients[0].Context != "gold" || clients[1].Context != "golddr" {
		t.Fatalf("LoadAll() contexts = %+v", clients)
	}
	if _, err := LoadAll(LoadOptions{Kubeconfig: path, Contexts: []string{"missing"}}); err == nil {
		t.Fatal("LoadAll() accepted an unknown context")
	}
}

func TestReadySucceedsWhileAnotherContextStalls(t *testing.T) {
	stalledStarted := make(chan struct{})
	stalledCanceled := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(stalledStarted)
		<-r.Context().Done()
		close(stalledCanceled)
	}))
	defer stalled.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stalledStarted:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"gitVersion":"v1.31.0"}`)
		case <-r.Context().Done():
		}
	}))
	defer healthy.Close()
	newClient := func(name, host string) *Client {
		client, err := kubernetes.NewForConfig(&rest.Config{Host: host})
		if err != nil {
			t.Fatal(err)
		}
		return &Client{Context: name, Kubernetes: client}
	}
	service := NewService(newClient("alpha", stalled.URL), newClient("zeta", healthy.URL))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.Ready(ctx); err != nil {
		t.Fatalf("one healthy context should be enough: %v", err)
	}
	select {
	case <-stalledCanceled:
	case <-ctx.Done():
		t.Fatal("stalled probe was not canceled")
	}
}
