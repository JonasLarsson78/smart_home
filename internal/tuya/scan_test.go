package tuya

import (
	"net/netip"
	"testing"
)

func TestHostsIn(t *testing.T) {
	hosts, err := hostsIn([]netip.Prefix{
		netip.MustParsePrefix("192.168.1.0/24"),
		netip.MustParsePrefix("192.168.1.77/24"), // same net again → no duplicates
		netip.MustParsePrefix("10.0.0.0/30"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 254+2 {
		t.Fatalf("got %d hosts, want 256", len(hosts))
	}
	if hosts[0].String() != "192.168.1.1" || hosts[253].String() != "192.168.1.254" {
		t.Errorf("range = %s..%s", hosts[0], hosts[253])
	}
	if _, err := hostsIn([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}); err == nil {
		t.Error("a /8 must be rejected")
	}
}
