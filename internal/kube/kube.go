// Package kube is a minimal, dependency-free Kubernetes REST client used by
// the provistron controller. It speaks the Kubernetes API directly with
// in-cluster service account credentials, so the controller needs no
// external Go modules (keep-dependencies-minimal per project spec).
package kube

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// Client is a minimal Kubernetes REST client.
type Client struct {
	host  string
	token string
	ns    string
	http  *http.Client
}

// InCluster builds a client from the pod's mounted service account.
func InCluster() (*Client, error) {
	tok, err := os.ReadFile(saDir + "/token")
	if err != nil {
		return nil, fmt.Errorf("read service account token: %w", err)
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("read service account CA: %w", err)
	}
	ns, err := os.ReadFile(saDir + "/namespace")
	if err != nil {
		return nil, fmt.Errorf("read service account namespace: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("parse service account CA bundle")
	}
	return &Client{
		host:  "https://kubernetes.default.svc",
		token: strings.TrimSpace(string(tok)),
		ns:    strings.TrimSpace(string(ns)),
		http: &http.Client{
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
			Timeout:   15 * time.Second,
		},
	}, nil
}

// Namespace returns the client's configured namespace.
func (c *Client) Namespace() string { return c.ns }

func (c *Client) do(ctx context.Context, method, path string, body []byte, contentType string) (*http.Response, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.host+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return c.http.Do(req)
}

func decodeErr(resp *http.Response, action string) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return fmt.Errorf("%s: HTTP %d: %s", action, resp.StatusCode, strings.TrimSpace(string(raw)))
}

// ComputeClassList is the unstructured list envelope for ComputeClass CRs.
type ComputeClassList struct {
	Items []json.RawMessage `json:"items"`
}

// ListComputeClasses lists ComputeClass resources in the client namespace.
func (c *Client) ListComputeClasses(ctx context.Context) (*ComputeClassList, error) {
	path := "/apis/cloud.google.com/v1/namespaces/" + c.ns + "/computeclasses"
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, decodeErr(resp, "list computeclasses")
	}
	var out ComputeClassList
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode computeclass list: %w", err)
	}
	return &out, nil
}

// PatchComputeClass applies a JSON merge patch to a ComputeClass.
func (c *Client) PatchComputeClass(ctx context.Context, name string, patch []byte) error {
	path := "/apis/cloud.google.com/v1/namespaces/" + c.ns + "/computeclasses/" + name
	resp, err := c.do(ctx, http.MethodPatch, path, patch, "application/merge-patch+json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return decodeErr(resp, "patch computeclass "+name)
	}
	return nil
}

// Event is the minimal core/v1 Event shape the controller reads and writes.
type Event struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Type    string `json:"type"`
}

// ListEvents lists events in the client namespace.
func (c *Client) ListEvents(ctx context.Context) ([]Event, error) {
	path := "/api/v1/namespaces/" + c.ns + "/events"
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, decodeErr(resp, "list events")
	}
	var out struct {
		Items []Event `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode events: %w", err)
	}
	return out.Items, nil
}

// PostEvent records a controller event against the given involved object.
func (c *Client) PostEvent(ctx context.Context, generateName, reason, eventType, message string, involvedObject map[string]any) error {
	body := map[string]any{
		"apiVersion":     "v1",
		"kind":           "Event",
		"metadata":       map[string]any{"generateName": generateName + "-"},
		"involvedObject": involvedObject,
		"reason":         reason,
		"type":           eventType,
		"message":        message,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	path := "/api/v1/namespaces/" + c.ns + "/events"
	resp, err := c.do(ctx, http.MethodPost, path, raw, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return decodeErr(resp, "post event "+reason)
	}
	return nil
}
