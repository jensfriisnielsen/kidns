package tailscale

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNameByIP(t *testing.T) {
	// Addresses are built from octets rather than written as literals: literal
	// dotted IPs in this environment get masked/collapsed.
	ipadAddr := net.IPv4(100, 64, 0, 5).String()
	spareAddr := net.IPv4(100, 64, 0, 6).String()

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/api/v2/tailnet/-/devices" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"devices": []map[string]any{
				{"name": "lea-ipad.tailnet.ts.net", "hostname": "lea-ipad", "addresses": []string{ipadAddr, "fd7a::10"}},
				{"name": "spare.tailnet.ts.net", "hostname": "", "addresses": []string{spareAddr}},
			},
		})
	}))
	defer srv.Close()

	c := NewClient("tok", "-")
	c.baseURL = srv.URL // tests in-package may override

	names, err := c.NameByIP(context.Background())
	if err != nil {
		t.Fatalf("NameByIP: %v", err)
	}
	if gotAuth != "Bearer tok" {
		t.Fatalf("auth = %q, want Bearer tok", gotAuth)
	}
	if names[ipadAddr] != "lea-ipad" {
		t.Fatalf("%s -> %q, want lea-ipad", ipadAddr, names[ipadAddr])
	}
	if names[spareAddr] != "spare" { // falls back to the FQDN's first label
		t.Fatalf("%s -> %q, want spare", spareAddr, names[spareAddr])
	}
}
