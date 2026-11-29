package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") != "pg_up" {
			t.Errorf("query = %q", r.URL.Query().Get("query"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"namespace":"db"},"value":[1735689600,"1"]}]}}`))
	}))
	defer server.Close()

	samples, err := NewClient(server.URL).Query(context.Background(), "pg_up")
	if err != nil {
		t.Fatalf("Query() error = %v", err)
	}
	if len(samples) != 1 || samples[0].Metric["namespace"] != "db" || samples[0].Value != "1" {
		t.Fatalf("Query() = %+v", samples)
	}
}

func TestNilClient(t *testing.T) {
	if NewClient("") != nil {
		t.Fatal("expected nil client")
	}
}

func TestClusterQueryRequiresAndQuotesAllSelectors(t *testing.T) {
	if _, err := ParseClusterQuery(`pg_up{ns={{namespace}}}`); err == nil {
		t.Fatal("incomplete cluster query was accepted")
	}
	query, err := ParseClusterQuery(`pg_up{ctx={{context}},ns={{namespace}},cluster={{name}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := query.ForCluster(`context"with\quotes`, "data", "db"); got != `pg_up{ctx="context\"with\\quotes",ns="data",cluster="db"}` {
		t.Fatalf("cluster query = %q", got)
	}
}
