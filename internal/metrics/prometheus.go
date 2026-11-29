// Package metrics queries an existing Prometheus-compatible API.
package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Sample is one instant vector sample.
type Sample struct {
	Metric    map[string]string `json:"metric"`
	Timestamp float64           `json:"timestamp"`
	Value     string            `json:"value"`
}

// Client queries Prometheus. A nil Client means metrics are not configured.
type Client struct {
	baseURL string
	http    *http.Client
}

func NewClient(baseURL string) *Client {
	if baseURL == "" {
		return nil
	}
	return &Client{baseURL: baseURL, http: &http.Client{Timeout: 15 * time.Second}}
}

func (c *Client) Query(ctx context.Context, query string) ([]Sample, error) {
	if c == nil {
		return nil, fmt.Errorf("Prometheus is not configured")
	}
	endpoint, err := url.Parse(c.baseURL + "/api/v1/query")
	if err != nil {
		return nil, fmt.Errorf("build Prometheus URL: %w", err)
	}
	parameters := endpoint.Query()
	parameters.Set("query", query)
	endpoint.RawQuery = parameters.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query Prometheus: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Prometheus returned %s", resp.Status)
	}

	var payload struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode Prometheus response: %w", err)
	}
	if payload.Status != "success" {
		return nil, fmt.Errorf("Prometheus query failed: %s", payload.Error)
	}
	if payload.Data.ResultType != "vector" {
		return nil, fmt.Errorf("Prometheus returned %s; an instant vector is required", payload.Data.ResultType)
	}

	result := make([]Sample, 0, len(payload.Data.Result))
	for _, item := range payload.Data.Result {
		if len(item.Value) != 2 {
			return nil, fmt.Errorf("Prometheus returned a malformed sample")
		}
		var timestamp float64
		var value string
		if err := json.Unmarshal(item.Value[0], &timestamp); err != nil {
			return nil, fmt.Errorf("decode sample timestamp: %w", err)
		}
		if err := json.Unmarshal(item.Value[1], &value); err != nil {
			return nil, fmt.Errorf("decode sample value: %w", err)
		}
		result = append(result, Sample{Metric: item.Metric, Timestamp: timestamp, Value: value})
	}
	return result, nil
}

// FormatTimestamp converts a Prometheus timestamp for display.
func FormatTimestamp(timestamp float64) string {
	seconds := int64(timestamp)
	nanoseconds := int64((timestamp - float64(seconds)) * float64(time.Second))
	return time.Unix(seconds, nanoseconds).UTC().Format(time.RFC3339)
}

// ValueFloat exposes a sample value for callers that need numeric comparison.
func (s Sample) ValueFloat() (float64, error) {
	return strconv.ParseFloat(s.Value, 64)
}
