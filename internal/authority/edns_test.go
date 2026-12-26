package authority

import (
	"encoding/binary"
	"testing"

	"codeberg.org/miekg/dns"
)

// ednsQuery appends a raw OPT record, because the library omits some sizes and versions.
func ednsQuery(t *testing.T, name string, size uint16, version byte) []byte {
	t.Helper()
	q := dns.NewMsg(name, dns.TypeTXT)
	if err := q.Pack(); err != nil {
		t.Fatal(err)
	}
	q.Data[11] = 1
	data := binary.BigEndian.AppendUint16(append(q.Data, 0, 0, 41), size)
	return append(data, 0, version, 0, 0, 0, 0)
}

func TestEDNSRepliesFollowRFC6891(t *testing.T) {
	a, _, w := fixture(t)
	for _, test := range []struct {
		name, query string
		size        uint16
		version     byte
		rcode       uint16
	}{
		{"zero size", w.Name, 0, 0, dns.RcodeSuccess},
		{"minimum size", w.Name, 512, 0, dns.RcodeSuccess},
		{"refused zone", "elsewhere.invalid.", 1232, 0, dns.RcodeRefused},
		{"unknown version", w.Name, 1232, 1, dns.RcodeBadVers},
		{"largest version", w.Name, 1232, 255, dns.RcodeBadVers},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := &dns.Msg{Data: a.Packet(ednsQuery(t, test.query, test.size, test.version), true, now)}
			if err := r.Unpack(); err != nil {
				t.Fatal(err)
			}
			if r.Rcode != test.rcode || r.UDPSize != 1232 || r.Version != 0 {
				t.Fatalf("rcode=%d size=%d version=%d", r.Rcode, r.UDPSize, r.Version)
			}
			if test.rcode != dns.RcodeSuccess && len(r.Answer)+len(r.Ns) != 0 {
				t.Fatal("a rejected query returns records")
			}
		})
	}
}
