package netx

import (
	"net"
	"testing"
)

func TestIsLAN(t *testing.T) {
	lan := []string{
		"127.0.0.1",       // loopback
		"::1",             // loopback v6
		"10.0.0.5",        // RFC1918
		"172.16.4.1",      // RFC1918
		"192.168.1.10",    // RFC1918
		"100.101.102.103", // CGNAT / Tailscale
		"169.254.1.1",     // link-local
		"fd00::1",         // IPv6 ULA
	}
	for _, s := range lan {
		if !IsLAN(net.ParseIP(s)) {
			t.Errorf("IsLAN(%s) = false, want true", s)
		}
	}

	notLAN := []string{
		"8.8.8.8",
		"1.1.1.1",
		"203.0.113.9",          // TEST-NET-3: documentation, deliberately not "ours"
		"2001:4860:4860::8888", // public v6
	}
	for _, s := range notLAN {
		if IsLAN(net.ParseIP(s)) {
			t.Errorf("IsLAN(%s) = true, want false", s)
		}
	}

	if IsLAN(nil) {
		t.Error("IsLAN(nil) = true, want false")
	}
}
