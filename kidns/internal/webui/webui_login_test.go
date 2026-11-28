package webui

import (
	"net"
	"net/url"
	"testing"

	"github.com/jensfriisnielsen/kidns/internal/store"
)

// Signing in must NOT touch the device store: no device is created at the
// client address and no existing unowned device is claimed for the user.
func TestLoginDoesNotAdoptADevice(t *testing.T) {
	f := newFixture(t)
	addr := net.IPv4(10, 20, 30, 99).String()

	form := url.Values{"username": {"lea"}, "password": {leaPassword}}
	req := postForm("/login", form)
	req.RemoteAddr = at(addr)
	if rec := do(f.ui, req); rec.Code != 303 {
		t.Fatalf("login: code=%d, want 303", rec.Code)
	}

	if _, err := f.st.GetDeviceByIP(addr); err == nil {
		t.Fatal("a device was adopted at the sign-in address")
	}

	// An existing unowned device must also be left alone: signing in from it
	// must not claim it. (The fixture's own seeded device already belongs to
	// lea, so we seed a fresh, owner-less one here.)
	unowned := net.IPv4(10, 20, 30, 98).String()
	if err := f.st.CreateDevice(&store.Device{Name: "spare", IP: unowned}); err != nil {
		t.Fatalf("seed unowned device: %v", err)
	}
	req2 := postForm("/login", form)
	req2.RemoteAddr = at(unowned)
	do(f.ui, req2)

	dev, err := f.st.GetDeviceByIP(unowned)
	if err != nil {
		t.Fatalf("seed device: %v", err)
	}
	if dev.Owner != "" {
		t.Fatalf("login claimed an existing device (owner=%q)", dev.Owner)
	}
}
