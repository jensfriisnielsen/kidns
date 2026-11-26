// Package netx holds small network helpers shared across the service.
package netx

import "net"

// IsLAN reports whether an address is on a network we consider "ours": loopback,
// RFC1918, link-local, IPv6 unique-local, or the CGNAT range Tailscale allocates
// from. Public addresses are excluded, so a phone on mobile data never gets
// recorded as a device's home address.
func IsLAN(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsPrivate() {
		return true
	}
	// CGNAT, where Tailscale addresses live, is not covered by IsPrivate: its
	// second octet runs from 64 to 127.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}
