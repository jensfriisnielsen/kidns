package store

import (
	"errors"
	"net"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir() + "/kidns.db")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustCreate(t *testing.T, s *Store, name, ip string) *Device {
	t.Helper()
	d := &Device{Name: name, IP: ip}
	if err := s.CreateDevice(d); err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
	return d
}

func TestCreateDeviceDefaultsNameToIP(t *testing.T) {
	s := newTestStore(t)
	ip := net.IPv4(10, 20, 30, 40).String()
	if err := s.CreateDevice(&Device{Name: "", IP: ip}); err != nil {
		t.Fatalf("create: %v", err)
	}
	d, err := s.GetDeviceByIP(ip)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if d.Name != ip {
		t.Fatalf("name = %q, want the ip", d.Name)
	}
}

func TestCreateDeviceRejectsDuplicateName(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateDevice(&Device{Name: "iPad", IP: net.IPv4(10, 20, 30, 41).String()}); err != nil {
		t.Fatalf("create: %v", err)
	}
	err := s.CreateDevice(&Device{Name: "ipad", IP: net.IPv4(10, 20, 30, 42).String()}) // case-insensitive clash
	if !errors.Is(err, ErrNameTaken) {
		t.Fatalf("err = %v, want ErrNameTaken", err)
	}
}

func TestCreateDeviceRejectsDuplicateIP(t *testing.T) {
	s := newTestStore(t)
	ip := net.IPv4(10, 20, 30, 43).String()
	if err := s.CreateDevice(&Device{Name: "a", IP: ip}); err != nil {
		t.Fatalf("create: %v", err)
	}
	err := s.CreateDevice(&Device{Name: "b", IP: ip})
	if !errors.Is(err, ErrIPTaken) {
		t.Fatalf("err = %v, want ErrIPTaken", err)
	}
}

func TestUpdateDeviceRejectsDuplicateNameButAllowsItself(t *testing.T) {
	s := newTestStore(t)
	mustCreate(t, s, "one", net.IPv4(10, 20, 30, 44).String())
	d := mustCreate(t, s, "two", net.IPv4(10, 20, 30, 45).String())

	if err := s.UpdateDevice(d); err != nil { // unchanged name/ip = fine
		t.Fatalf("self update: %v", err)
	}
	d.Name = "One"
	if err := s.UpdateDevice(d); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("err = %v, want ErrNameTaken", err)
	}
}
