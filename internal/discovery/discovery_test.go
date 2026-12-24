package discovery

import (
	"github.com/grandcat/zeroconf"
	"net"
	"testing"
)

func TestCandidate(t *testing.T) {
	for _, test := range []struct {
		name  string
		valid bool
	}{{"PHILIPS_HD9285_2_FIXTURE", true}, {"PHILIPS_HD928X_FIXTURE", true}, {"Printer", false}, {"HD92850", false}, {"PHILIPS_HD9875_FIXTURE", true}, {"PHILIPS_HD9880_FIXTURE", true}, {"PHILIPS_NA350_FIXTURE", true}} {
		d, ok := candidate(&zeroconf.ServiceEntry{ServiceRecord: zeroconf.ServiceRecord{Instance: test.name}, Port: 80, AddrIPv4: []net.IP{net.ParseIP("192.0.2.10")}}, "http")
		if ok != test.valid || (ok && (d.Host != "192.0.2.10" || d.Port != 80)) {
			t.Fatalf("unexpected discovery: %+v %v", d, ok)
		}
	}
}
