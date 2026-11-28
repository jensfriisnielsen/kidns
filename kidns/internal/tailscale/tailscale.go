// Package tailscale is a tiny read-only client for the Tailscale API's device
// list. It is used to put a human name on a device kidns discovered on the
// network, matching the address kidns saw to the device's tailnet addresses.
package tailscale

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a read-only Tailscale API client. A zero token means "disabled";
// callers should construct it only when a token is configured.
type Client struct {
	baseURL string
	token   string
	tailnet string
	http    *http.Client
}

// NewClient builds a client. tailnet "" or "-" means the token's own tailnet.
func NewClient(token, tailnet string) *Client {
	if tailnet == "" {
		tailnet = "-"
	}
	return &Client{
		baseURL: "https://api.tailscale.com",
		token:   token,
		tailnet: tailnet,
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// NewClientWithBaseURL is like NewClient but targets a specific API base URL.
// It exists for tests (and deployments with a self-hosted proxy in front of the
// API); production callers use NewClient. An empty baseURL keeps the default.
func NewClientWithBaseURL(baseURL, token, tailnet string) *Client {
	c := NewClient(token, tailnet)
	if baseURL != "" {
		c.baseURL = strings.TrimRight(baseURL, "/")
	}
	return c
}

// Device is the subset of a Tailscale device we use.
type Device struct {
	Name      string   `json:"name"`      // FQDN, e.g. host.tailnet.ts.net
	Hostname  string   `json:"hostname"`  // short name
	Addresses []string `json:"addresses"` // 100.x.y.z and/or IPv6
}

type devicesResponse struct {
	Devices []Device `json:"devices"`
}

// Devices lists every device in the tailnet.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	u := c.baseURL + "/api/v2/tailnet/" + url.PathEscape(c.tailnet) + "/devices?fields=all"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tailscale devices: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tailscale devices: HTTP %d: %s", resp.StatusCode, string(body))
	}
	var out devicesResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decoding tailscale devices: %w", err)
	}
	return out.Devices, nil
}

// NameByIP maps every device address to its short hostname (falling back to the
// first label of the FQDN), so an address kidns saw can be given a real name.
func (c *Client) NameByIP(ctx context.Context) (map[string]string, error) {
	devices, err := c.Devices(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(devices))
	for _, d := range devices {
		name := d.Hostname
		if name == "" {
			name = strings.SplitN(d.Name, ".", 2)[0]
		}
		if name == "" {
			continue
		}
		for _, a := range d.Addresses {
			out[a] = name
		}
	}
	return out, nil
}
