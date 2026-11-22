// Package technitium is a client for the subset of Technitium DNS Server's REST API that
// the glue service needs: reading/writing the "Advanced Blocking" app's config (per-group
// policy), querying logs, and device IP->group mapping.
//
// TODO(verify): this client was written against documentation/source review, not a live
// instance (no network/Technitium available in the environment it was written in).
// Exact endpoint paths, parameter names, and response shapes should be checked against
// https://github.com/TechnitiumSoftware/DnsServer/blob/master/APIDOCS.md and a real
// running instance before depending on this in production.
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
	// TODO(verify): Technitium's documented auth convention has varied across versions/
	// summaries we found (a `?token=` query parameter historically, vs. an `Authorization:
	// Bearer <token>` header in one doc summary). We send it as a query param here, which
	// is the longer-standing convention; confirm against a live instance and switch to a
	// header if that's what the running version actually expects.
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
		// Some endpoints (e.g. apps/config/get) return the app's own config directly,
		// without the status envelope - that's fine, not every response has one.
		return nil
	}
	if env.Status != "" && env.Status != "ok" {
		return fmt.Errorf("technitium API error: %s", env.ErrorMessage)
	}
	return nil
}
