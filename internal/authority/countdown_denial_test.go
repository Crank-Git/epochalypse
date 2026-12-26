package authority

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/Crank-Git/epochalypse/internal/countdown"
	"github.com/Crank-Git/epochalypse/internal/installation"
)

func countdownEvents(t *testing.T, store *countdown.Store, count int) []countdown.Record {
	t.Helper()
	records := make([]countdown.Record, count)
	for i := range records {
		record, err := store.Create(context.Background(), countdown.Input{Title: "Unlisted event", EventAt: now.Add(time.Hour).Format(time.RFC3339)}, now)
		if err != nil {
			t.Fatal(err)
		}
		records[i] = record
	}
	return records
}

func denialNames(zone string, record countdown.Record) []string {
	label := strings.TrimSuffix(record.Name, "."+zone)
	names := []string{"!", "*", "a", "b~", "c", "c0", "cg", "d", "~", "/", "]", "[", "x.y.missing", "x." + label, "*." + label,
		label + "!", label + "0", label[:32], "x." + label + "!", "c" + strings.Repeat("0", 32), "c" + strings.Repeat("f", 32)}
	for _, fill := range []string{"!", "0", "c", "~"} {
		names = append(names, strings.Repeat(fill, 63), "c"+strings.Repeat(fill, 62), label+strings.Repeat(fill, 30))
	}
	// A name beyond the DNS limit cannot reach the authority.
	return slices.DeleteFunc(names, func(name string) bool { return len(name)+len(zone)+2 > 255 })
}

func covers(nsec *dns.NSEC, name, zone string) bool {
	return compareName(nsec.Hdr.Name, name) < 0 && (nsec.NextDomain == zone || compareName(name, nsec.NextDomain) < 0)
}

func denialProofs(t *testing.T, a *Authority, reply *dns.Msg) []*dns.NSEC {
	t.Helper()
	var proofs []*dns.NSEC
	if len(reply.Ns) < 4 || len(reply.Ns)%2 != 0 {
		t.Fatalf("incomplete denial: %s", reply)
	}
	for i := 0; i < len(reply.Ns); i += 2 {
		if err := reply.Ns[i+1].(*dns.RRSIG).Verify(a.key.PublicKey(), []dns.RR{reply.Ns[i]}, &dns.SignOption{}); err != nil {
			t.Fatalf("denial signature: %v\n%s", err, reply)
		}
		if nsec, ok := reply.Ns[i].(*dns.NSEC); ok {
			proofs = append(proofs, nsec)
		}
	}
	return proofs
}

func TestCountdownDenialProvesAbsenceWithoutOtherEventNames(t *testing.T) {
	longZone := strings.Repeat(strings.Repeat("z", 54)+".", 4)
	for _, zone := range []string{"countdown.example.", longZone} {
		store, err := countdown.Open(t.TempDir(), installation.DefaultLimits(), zone)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		signer := countdownSignerFixture(t, zone)
		a := &Authority{zone: zone, nameserver: "ns.lab.invalid.", countdowns: store, countdownSigner: signer, key: signer}
		events := countdownEvents(t, store, 8)
		for _, relative := range denialNames(zone, events[0]) {
			name := relative + "." + zone
			reply := query(t, a, name, dns.TypeTXT, true, false, now)
			if reply.Rcode != dns.RcodeNameError || len(reply.Answer) != 0 {
				t.Fatalf("missing name %s: %s", name, reply)
			}
			checkDenial(t, denialProofs(t, a, reply), name, zone, events)
		}
	}
}

func checkDenial(t *testing.T, proofs []*dns.NSEC, name, zone string, events []countdown.Record) {
	t.Helper()
	encloser := zone
	if strings.HasSuffix(name, "."+events[0].Name) {
		encloser = events[0].Name
	}
	for _, missing := range []string{name, "*." + encloser} {
		if !slices.ContainsFunc(proofs, func(nsec *dns.NSEC) bool { return covers(nsec, missing, zone) }) {
			t.Fatalf("no proof covers %s: %v", missing, proofs)
		}
	}
	for _, nsec := range proofs {
		for i, event := range events {
			if covers(nsec, event.Name, zone) {
				t.Fatalf("the proof denies an event: %s", nsec)
			}
			if nsec.Hdr.Name == event.Name && !slices.Contains(nsec.TypeBitMap, dns.TypeTXT) {
				t.Fatalf("the proof denies an event TXT: %s", nsec)
			}
			if i > 0 && strings.Contains(nsec.String(), event.Name) {
				t.Fatalf("the proof reveals another event: %s", nsec)
			}
		}
	}
}

func TestCountdownNodesRevealNoOtherEventName(t *testing.T) {
	a, store := countdownAuthorityFixture(t)
	events := countdownEvents(t, store, 8)
	for _, name := range []string{a.zone, events[0].Name} {
		for _, typ := range []uint16{dns.TypeNSEC, dns.TypeRRSIG, dns.TypeAAAA, dns.TypeSOA, dns.TypeNS, dns.TypeDNSKEY, dns.TypeTXT} {
			reply := query(t, a, name, typ, true, false, now)
			if reply.Rcode != dns.RcodeSuccess || len(reply.Answer)+len(reply.Ns) == 0 {
				t.Fatalf("existing name: %s", reply)
			}
			for _, event := range events[1:] {
				if strings.Contains(reply.String(), event.Name) {
					t.Fatalf("the response reveals another event: %s", reply)
				}
			}
			if len(reply.Answer) == 0 {
				for _, nsec := range denialProofs(t, a, reply) {
					if nsec.Hdr.Name != name || slices.Contains(nsec.TypeBitMap, typ) {
						t.Fatalf("NODATA proof: %s", nsec)
					}
				}
			}
		}
	}
}

type countingSigner struct {
	infrastructureSigner
	calls int
}

func (s *countingSigner) SignInfrastructure(records []dns.RR, now time.Time) (*dns.RRSIG, error) {
	s.calls++
	return s.infrastructureSigner.SignInfrastructure(records, now)
}

func TestCountdownQueryCostExcludesOtherEvents(t *testing.T) {
	a, store := countdownAuthorityFixture(t)
	events := countdownEvents(t, store, 20)
	signer := &countingSigner{infrastructureSigner: a.key}
	a.key = signer
	for _, name := range []string{a.zone, events[0].Name, "missing." + a.zone} {
		signer.calls = 0
		_ = query(t, a, name, dns.TypeTXT, true, false, now)
		if signer.calls > 3 {
			t.Fatalf("%s requires %d infrastructure signatures", name, signer.calls)
		}
	}
}
