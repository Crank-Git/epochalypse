package authority

import (
	"slices"
	"strings"

	"codeberg.org/miekg/dns"
	"github.com/Crank-Git/epochalypse/internal/countdown"
)

// Every event label starts with this letter and contains 32 hexadecimal digits.
const eventPrefix = "c"

var (
	apexTypes  = []uint16{dns.TypeNS, dns.TypeSOA, dns.TypeNSEC, dns.TypeDNSKEY}
	eventTypes = []uint16{dns.TypeTXT, dns.TypeNSEC}
)

// answerCountdown signs only the records that one query needs.
// A signature for each event lets a small query rate exhaust the authority.
func (a *Authority) answerCountdown(reply *dns.Msg, q question) error {
	label := a.eventLabel(q.name)
	record, exists, err := a.countdowns.Lookup(label + "." + a.zone)
	if err != nil {
		return err
	}
	var types []uint16
	if label == "" {
		types = apexTypes
	} else if exists && q.name == record.Name {
		types = eventTypes
	}
	if types != nil && q.typ == dns.TypeRRSIG {
		q.secure = true
		for _, typ := range types {
			records, err := a.countdownRecords(q, typ, record)
			if err != nil {
				return err
			}
			reply.Answer = append(reply.Answer, records[1])
		}
		return nil
	}
	if slices.Contains(types, q.typ) {
		reply.Answer, err = a.countdownRecords(q, q.typ, record)
		return err
	}
	if types == nil {
		reply.Rcode = dns.RcodeNameError
	}
	return a.denyCountdown(reply, q, label, exists)
}

// eventLabel returns the label directly below the zone, or an empty string at the zone apex.
func (a *Authority) eventLabel(name string) string {
	relative := strings.TrimSuffix(strings.TrimSuffix(name, a.zone), ".")
	return relative[strings.LastIndexByte(relative, '.')+1:]
}

func (a *Authority) countdownRecords(q question, typ uint16, record countdown.Record) ([]dns.RR, error) {
	header := dns.Header{Name: a.zone, TTL: 60, Class: dns.ClassINET}
	switch typ {
	case dns.TypeTXT:
		return a.eventRecords(q, record)
	case dns.TypeDNSKEY:
		return a.signedRecord(q, a.key.PublicKey())
	case dns.TypeNS:
		return a.signedRecord(q, &dns.NS{Hdr: header, Ns: a.nameserver})
	case dns.TypeSOA:
		return a.signedRecord(q, a.soa(header, uint32(q.now.Unix()))) // #nosec G115 -- SOA serials deliberately wrap modulo 2^32.
	}
	if q.name == a.zone {
		return a.signedRecord(q, a.apexNSEC())
	}
	return a.signedRecord(q, a.nsec(a.eventLabel(q.name), a.labelAfter(a.eventLabel(q.name)), eventTypes))
}

func (a *Authority) eventRecords(q question, record countdown.Record) ([]dns.RR, error) {
	ttl := record.Timing(q.now).AuthoritativeTTL
	txt, sig, _, err := a.countdownSigner.Records(record, q.now)
	if err != nil {
		return nil, err
	}
	txt.Hdr.TTL, sig.Hdr.TTL = ttl, ttl
	return recordsFor([]dns.RR{txt, sig}, q.secure), nil
}

func (a *Authority) signedRecord(q question, rr dns.RR) ([]dns.RR, error) {
	if !q.secure {
		return []dns.RR{rr}, nil
	}
	sig, err := a.key.SignInfrastructure([]dns.RR{rr}, q.now)
	if err != nil {
		return nil, err
	}
	return []dns.RR{rr, sig}, nil
}

// denyCountdown proves absence with synthesized NSEC names, as RFC 4470 permits.
// A real neighbor name leads to the public title of an event that its owner did not share.
func (a *Authority) denyCountdown(reply *dns.Msg, q question, label string, exists bool) error {
	var err error
	reply.Ns, err = a.countdownRecords(q, dns.TypeSOA, countdown.Record{})
	if err != nil || !q.secure {
		return err
	}
	var proofs []*dns.NSEC
	switch {
	case exists:
		// The range covers every name below the event, including the wildcard.
		proofs = []*dns.NSEC{a.nsec(label, a.labelAfter(label), eventTypes)}
	case label < eventPrefix:
		proofs = []*dns.NSEC{a.apexNSEC()}
	default:
		cover, err := a.coverNSEC(label)
		if err != nil {
			return err
		}
		proofs = []*dns.NSEC{cover, a.apexNSEC()}
	}
	for _, proof := range proofs {
		records, err := a.signedRecord(q, proof)
		if err != nil {
			return err
		}
		reply.Ns = append(reply.Ns, records...)
	}
	return nil
}

func (a *Authority) nsec(label, next string, types []uint16) *dns.NSEC {
	bitmap := append([]uint16{dns.TypeRRSIG}, types...)
	if !slices.Contains(types, dns.TypeNSEC) {
		bitmap = append(bitmap, dns.TypeNSEC)
	}
	slices.Sort(bitmap)
	return &dns.NSEC{Hdr: dns.Header{Name: a.zoneName(label), TTL: 60, Class: dns.ClassINET}, NextDomain: a.zoneName(next), TypeBitMap: bitmap}
}

// apexNSEC covers the wildcard, because every event label follows the event prefix.
func (a *Authority) apexNSEC() *dns.NSEC { return a.nsec("", eventPrefix, apexTypes) }

func (a *Authority) coverNSEC(label string) (*dns.NSEC, error) {
	before := a.labelBefore(label)
	// A true bitmap prevents a resolver from denying an event at the first name of the range.
	_, exists, err := a.countdowns.Lookup(a.zoneName(before))
	if err != nil {
		return nil, err
	}
	var types []uint16
	if exists {
		types = eventTypes
	}
	return a.nsec(before, a.labelAfter(label), types), nil
}

func (a *Authority) zoneName(label string) string {
	if label == "" {
		return a.zone
	}
	return label + "." + a.zone
}

// fits applies the 63-octet label limit and the 255-octet name limit.
func (a *Authority) fits(label string) bool {
	return len(label) <= 63 && len(label)+len(a.zone)+2 <= 255
}

// labelBefore returns an earlier label with no event label between the two.
// A tilde cannot occur in an event label.
func (a *Authority) labelBefore(label string) string {
	last := len(label) - 1
	for c := label[last] - 1; c >= '!'; c-- {
		if !zoneOctet(c) {
			continue
		}
		before := label[:last] + string(c)
		if a.fits(before + "~") {
			return before + "~"
		}
		return before
	}
	return label[:last]
}

// labelAfter returns a later label with no event label between the two.
// An empty result selects the zone apex, which ends the NSEC chain.
func (a *Authority) labelAfter(label string) string {
	if a.fits(label + "0") {
		return label + "0"
	}
	label = strings.TrimRight(label, "~")
	if label == "" {
		return ""
	}
	last := len(label) - 1
	c := label[last] + 1
	for !zoneOctet(c) {
		c++
	}
	return label[:last] + string(c)
}

// zoneOctet reports an octet that survives wireNamePolicy and canonical lowercase conversion.
func zoneOctet(c byte) bool { return supportedLabel([]byte{c}) && (c < 'A' || c > 'Z') }
