// Package technitium is a client for the subset of Technitium DNS Server's REST API that
// the glue service needs: reading/writing the "Advanced Blocking" app's config (per-group
// policy), querying logs, and device IP->group mapping.
//
// The Advanced Blocking config shape (the {"response":{"config":"<json string>"}}
// envelope, the required per-group keys, and the `networkGroupMap` client map) was
// verified against a live Advanced Blocking 11.2.1 instance; see advancedblocking.go.
// The remaining TODO(verify) notes below cover endpoints not yet exercised live.
package technitium

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client

	// Identifies which installed query-log storage app's data /api/logs/query should
	// read - CONFIRMED required params (not optional) per Technitium's APIDOCS.md. These
	// default to the "Query Logs (Sqlite)" app this project's README has you install.
	logAppName      string
	logAppClassPath string

	// Guards read-modify-write sequences against the Advanced Blocking app's config and
	// against groupMap, so a scheduler tick and an API-triggered change never race.
	mu sync.Mutex
}

func NewClient(baseURL, token, logAppName, logAppClassPath string) *Client {
	return &Client{
		baseURL:         strings.TrimRight(baseURL, "/"),
		token:           token,
		logAppName:      logAppName,
		logAppClassPath: logAppClassPath,
		httpClient:      &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, out any) error {
	if query == nil {
		query = url.Values{}
	}
	// Auth is sent as the `token` query parameter. Confirmed against the live instance:
	// the API accepts `?token=<apikey>` (this is Technitium's documented convention for
	// the /api endpoints); an `Authorization: Bearer` header also works.
	query.Set("token", c.token)

	reqURL := c.baseURL + path + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, reqURL, nil)
	if err != nil {
		return err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("technitium request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("technitium request %s %s: HTTP %d: %s", method, path, resp.StatusCode, string(body))
	}

	// Technitium's convention is to return HTTP 200 with a {"status":"error",...} body
	// for logical errors, not a non-200 status code - catch that before decoding into out.
	if err := checkStatus(body); err != nil {
		return fmt.Errorf("technitium request %s %s: %w", method, path, err)
	}

	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding response from %s %s: %w (body: %s)", method, path, err, truncate(string(body), 500))
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, query, out)
}

// Technitium's HTTP API accepts both GET and POST for most calls; we use POST for
// anything that mutates state, per its documented convention.
func (c *Client) post(ctx context.Context, path string, query url.Values, out any) error {
	return c.doJSON(ctx, http.MethodPost, path, query, out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// apiEnvelope is Technitium's standard response wrapper: {"status": "ok"|"error", ...}.
type apiEnvelope struct {
	Status       string `json:"status"`
	ErrorMessage string `json:"errorMessage"`
}

func checkStatus(raw json.RawMessage) error {
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		// A response that is not the standard envelope (unparseable as an object) is
		// passed through; the caller decodes what it needs.
		return nil
	}
	if env.Status != "" && env.Status != "ok" {
		return fmt.Errorf("technitium API error: %s", env.ErrorMessage)
	}
	return nil
}
