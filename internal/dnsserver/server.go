package dnsserver

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

// Handler adapts a Resolver to the miekg/dns handler interface.
type Handler struct{ R *Resolver }

func (h Handler) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	m := new(dns.Msg)
	m.SetReply(req)
	m.Authoritative = true
	if len(req.Question) != 1 || req.Opcode != dns.OpcodeQuery {
		m.Rcode = dns.RcodeNotImplemented
		_ = w.WriteMsg(m)
		return
	}
	q := req.Question[0]
	name := strings.ToLower(q.Name)
	z := h.R.Zone
	if !strings.HasSuffix(name, z.Origin) {
		m.Authoritative = false
		m.Rcode = dns.RcodeRefused
		_ = w.WriteMsg(m)
		return
	}
	hdr := func(rrtype uint16, ttl uint32) dns.RR_Header {
		return dns.RR_Header{Name: q.Name, Rrtype: rrtype, Class: dns.ClassINET, Ttl: ttl}
	}
	switch q.Qtype {
	case dns.TypeSOA:
		m.Answer = append(m.Answer, h.soa())
	case dns.TypeNS:
		if name == z.Origin {
			m.Answer = append(m.Answer, &dns.NS{Hdr: hdr(dns.TypeNS, 3600), Ns: z.NS})
		}
	default:
		ans := h.R.Lookup(name, dns.TypeToString[q.Qtype])
		if !ans.NameExists && name != z.Origin {
			m.Rcode = dns.RcodeNameError
			m.Ns = append(m.Ns, h.soa())
			break
		}
		for _, v := range ans.Values {
			if rr := buildRR(hdr, ans, v); rr != nil {
				m.Answer = append(m.Answer, rr)
			}
		}
		if len(m.Answer) == 0 {
			m.Ns = append(m.Ns, h.soa()) // NODATA
		}
	}
	m.Truncate(dnsSize(w, req))
	_ = w.WriteMsg(m)
}

func dnsSize(w dns.ResponseWriter, req *dns.Msg) int {
	if _, ok := w.RemoteAddr().(*net.TCPAddr); ok {
		return dns.MaxMsgSize
	}
	if o := req.IsEdns0(); o != nil {
		return int(o.UDPSize())
	}
	return dns.MinMsgSize
}

func buildRR(hdr func(uint16, uint32) dns.RR_Header, a Answer, v string) dns.RR {
	switch a.Type {
	case "A":
		if ip := net.ParseIP(v); ip != nil {
			return &dns.A{Hdr: hdr(dns.TypeA, a.TTL), A: ip.To4()}
		}
	case "AAAA":
		if ip := net.ParseIP(v); ip != nil {
			return &dns.AAAA{Hdr: hdr(dns.TypeAAAA, a.TTL), AAAA: ip}
		}
	case "CNAME":
		return &dns.CNAME{Hdr: hdr(dns.TypeCNAME, a.TTL), Target: v}
	case "TXT":
		return &dns.TXT{Hdr: hdr(dns.TypeTXT, a.TTL), Txt: []string{v}}
	}
	return nil
}

func (h Handler) soa() dns.RR {
	z := h.R.Zone
	return &dns.SOA{
		Hdr: dns.RR_Header{Name: z.Origin, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
		Ns:  z.NS, Mbox: "hostmaster." + z.Origin, Serial: z.Serial,
		Refresh: 3600, Retry: 600, Expire: 86400, Minttl: 60,
	}
}

// Serve runs UDP and TCP listeners on addr until ctx is cancelled.
func Serve(ctx context.Context, addr string, h dns.Handler) error {
	udp := &dns.Server{Addr: addr, Net: "udp", Handler: h}
	tcp := &dns.Server{Addr: addr, Net: "tcp", Handler: h}
	errc := make(chan error, 2)
	go func() { errc <- udp.ListenAndServe() }()
	go func() { errc <- tcp.ListenAndServe() }()
	select {
	case err := <-errc:
		_ = udp.Shutdown()
		_ = tcp.Shutdown()
		return err
	case <-ctx.Done():
		_ = udp.Shutdown()
		return tcp.Shutdown()
	}
}

// Prober actively probes the zone's health checks and implements Health.
type Prober struct {
	Zone   *Zone
	Client *http.Client

	mu    sync.RWMutex
	state map[string]bool
}

func NewProber(z *Zone) *Prober {
	return &Prober{Zone: z, Client: &http.Client{Timeout: 2 * time.Second}, state: map[string]bool{}}
}

// Healthy returns the last probed state; unknown checks count as healthy.
func (p *Prober) Healthy(id string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	v, ok := p.state[id]
	return !ok || v
}

func (p *Prober) probe(hc HealthCheck) bool {
	switch hc.Type {
	case "tcp":
		c, err := net.DialTimeout("tcp", hc.Target, 2*time.Second)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	case "http":
		resp, err := p.Client.Get("http://" + hc.Target + hc.Path)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode >= 200 && resp.StatusCode < 400
	}
	return false
}

// CheckOnce probes every health check once.
func (p *Prober) CheckOnce() {
	var wg sync.WaitGroup
	for id, hc := range p.Zone.HealthChecks {
		wg.Add(1)
		go func(id string, hc HealthCheck) {
			defer wg.Done()
			ok := p.probe(hc)
			p.mu.Lock()
			p.state[id] = ok
			p.mu.Unlock()
		}(id, hc)
	}
	wg.Wait()
}

// Run probes repeatedly until ctx ends.
func (p *Prober) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.CheckOnce()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
