// Package advisor is a client for the Google Cloud Capacity Advisor API.
//
// It supports a configurable base URL so it can point at either the real GCP
// endpoint or a local mock (e.g. the mock-advisor server in this repo). When
// the endpoint is not Google's, OAuth is skipped and plain HTTP is allowed,
// which makes local end-to-end testing possible.
package advisor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultEndpoint is the real GCP Capacity Advisor REST base URL.
const DefaultEndpoint = "https://capacityadvisor.googleapis.com"

// Query describes a single Capacity Advisor capacity request.
type Query struct {
	MachineFamily string
	MachineType   string
	Zones         []string
	InstanceCount int
}

// Shard is one concrete placement recommendation returned by the API.
type Shard struct {
	Zone          string `json:"zone"`
	MachineType   string `json:"machineType"`
	InstanceCount int    `json:"instanceCount"`
}

// Scores holds the two Capacity Advisor signals used by the scoring engine.
type Scores struct {
	Obtainability float64 `json:"obtainability"`
	UptimeScore   float64 `json:"uptimeScore"`
}

// Recommendation is one scored candidate returned by the API.
type Recommendation struct {
	Scores  Scores  `json:"scores"`
	Shards  []Shard `json:"shards"`
	Message string  `json:"message,omitempty"`
}

// Response mirrors the GCP Capacity Advisor advice response shape.
type Response struct {
	Recommendations []Recommendation `json:"recommendations"`
	Error           *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Client talks to the Capacity Advisor API.
type Client struct {
	BaseURL    string
	Project    string
	Region     string
	APIKey     string
	HTTPClient *http.Client
}

// NewClient builds a client for the given base URL, project and region.
func NewClient(baseURL, project, region string) *Client {
	if baseURL == "" {
		baseURL = DefaultEndpoint
	}
	return &Client{
		BaseURL: baseURL,
		Project: project,
		Region:  region,
		HTTPClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// IsGoogle reports whether the client is pointed at the real GCP endpoint.
func (c *Client) IsGoogle() bool {
	return strings.HasPrefix(c.BaseURL, "https://capacityadvisor.googleapis.com")
}

// Advise queries capacity advice for a single machine family.
func (c *Client) Advise(ctx context.Context, q Query) (*Response, error) {
	url := fmt.Sprintf("%s/compute/v1/projects/%s/regions/%s/advice/capacity",
		strings.TrimRight(c.BaseURL, "/"), c.Project, c.Region)

	body := map[string]any{
		"machineFamily": q.MachineFamily,
		"targetQuantities": []map[string]any{
			{"machineType": q.MachineType, "zones": q.Zones, "instanceCount": q.InstanceCount},
		},
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.IsGoogle() && c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	var out Response
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("malformed advisor response (HTTP %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := out.Error.Message
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &out, fmt.Errorf("capacity advisor HTTP %d: %s", resp.StatusCode, msg)
	}
	return &out, nil
}
