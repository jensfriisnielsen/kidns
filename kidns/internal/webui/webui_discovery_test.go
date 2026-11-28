package webui

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jensfriisnielsen/kidns/internal/tailscale"
	"github.com/jensfriisnielsen/kidns/internal/technitium"
)

// TestDevicesPagePrefillsTailscaleName: a client seen in the query log that the
// tailnet also knows about is offered for adoption under its Tailscale hostname.
func TestDevicesPagePrefillsTailscaleName(t *testing.T) {
	f := newFixture(t)
	discAddr := net.IPv4(10, 20, 30, 70).String()
	fakeQueryLog(t, f, []technitium.LogEntry{
		{Timestamp: time.Now().Add(-time.Minute), ClientIP: discAddr, QName: "example.test", QType: "A"},
	})

	// A Tailscale API mock that names that address.
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"devices": []map[string]any{
				{"name": "lea-ipad.tailnet.ts.net", "hostname": "lea-ipad", "addresses": []string{discAddr}},
			},
		})
	}))
	t.Cleanup(tsSrv.Close)
	f.ui.ts = tailscale.NewClientWithBaseURL(tsSrv.URL, "tok", "-")

	cookie, _ := adminLogin(t, f)
	body := getAs(f.ui, "/devices", cookie).Body.String()
	if !strings.Contains(body, `name="name" value="lea-ipad"`) {
		t.Fatalf("discovery adopt form should prefill the tailscale name; body missing it")
	}
}
