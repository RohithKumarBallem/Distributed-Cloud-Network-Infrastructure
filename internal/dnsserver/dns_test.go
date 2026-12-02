package dnsserver

import (
	"net"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

func testZone(t *testing.T) *Zone {
	t.Helper()
	z := &Zone{
		Origin:       "svc.internal",
		HealthChecks: map[string]HealthCheck{"east": {Type: "tcp", Target: "10.0.1.10:80"}, "west": {Type: "tcp", Target: "10.0.2.10:80"}},
		Records: []Record{
			{Name: "api.svc.internal", Type: "A", TTL: 30, Values: []string{"10.0.1.10"}},
			{Name: "alias.svc.internal", Type: "CNAME", Values: []string{"api.svc.internal"}},
			{Name: "txt.svc.internal", Type: "TXT", Values: []string{"hello"}},
			{Name: "*.apps.svc.internal", Type: "A", Values: []string{"10.0.9.9"}},
			{Name: "w.svc.internal", Type: "A", Policy: Weighted, SetID: "east", Weight: 90, Values: []string{"10.0.1.10"}, HealthCheck: "east"},
			{Name: "w.svc.internal", Type: "A", Policy: Weighted, SetID: "west", Weight: 10, Values: []string{"10.0.2.10"}, HealthCheck: "west"},
			{Name: "f.svc.internal", Type: "A", Policy: Failover, SetID: "p", Failover: "primary", Values: []string{"10.0.1.10"}, HealthCheck: "east"},
			{Name: "f.svc.internal", Type: "A", Policy: Failover, SetID: "s", Failover: "secondary", Values: []string{"10.0.2.10"}},
			{Name: "m.svc.internal", Type: "A", Policy: Multivalue, SetID: "1", Values: []string{"10.0.1.10"}, HealthCheck: "east"},
			{Name: "m.svc.internal", Type: "A", Policy: Multivalue, SetID: "2", Values: []string{"10.0.2.10"}, HealthCheck: "west"},
		},
	}
	if err := z.Validate(); err != nil {
		t.Fatal(err)
	}
	return z
}

func TestSimpleCNAMEWildcard(t *testing.T) {
	r := NewResolver(testZone(t), nil)
	if a := r.Lookup("api.svc.internal.", "A"); len(a.Values) != 1 || a.TTL != 30 {
		t.Fatalf("simple: %+v", a)
	}
	if a := r.Lookup("alias.svc.internal", "A"); a.Type != "CNAME" || a.Values[0] != "api.svc.internal." {
		t.Fatalf("cname: %+v", a)
	}
	if a := r.Lookup("x.apps.svc.internal", "A"); len(a.Values) != 1 || a.Values[0] != "10.0.9.9" {
		t.Fatalf("wildcard: %+v", a)
	}
	if a := r.Lookup("nothing.svc.internal", "A"); a.NameExists || len(a.Values) != 0 {
		t.Fatalf("nxdomain: %+v", a)
	}
	if a := r.Lookup("api.svc.internal", "AAAA"); !a.NameExists || len(a.Values) != 0 {
		t.Fatalf("nodata: %+v", a)
	}
}

func TestWeightedFollowsWeightsAndHealth(t *testing.T) {
	h := &StaticHealth{}
	r := NewResolver(testZone(t), h)
	count := map[string]int{}
	for i := 0; i < 5000; i++ {
		count[r.Lookup("w.svc.internal", "A").Values[0]]++
	}
	east := float64(count["10.0.1.10"]) / 5000
	if east < 0.86 || east > 0.94 {
		t.Fatalf("east share %.3f not near 0.9: %v", east, count)
	}
	h.SetHealthy("east", false)
	for i := 0; i < 200; i++ {
		if v := r.Lookup("w.svc.internal", "A").Values[0]; v != "10.0.2.10" {
			t.Fatalf("unhealthy target returned: %s", v)
		}
	}
	h.SetHealthy("west", false) // everything down: still answers
	if len(r.Lookup("w.svc.internal", "A").Values) != 1 {
		t.Fatal("must answer even when all targets are unhealthy")
	}
}

func TestFailover(t *testing.T) {
	h := &StaticHealth{}
	r := NewResolver(testZone(t), h)
	if v := r.Lookup("f.svc.internal", "A").Values[0]; v != "10.0.1.10" {
		t.Fatalf("primary expected, got %s", v)
	}
	h.SetHealthy("east", false)
	if v := r.Lookup("f.svc.internal", "A").Values[0]; v != "10.0.2.10" {
		t.Fatalf("secondary expected, got %s", v)
	}
	h.SetHealthy("east", true)
	if v := r.Lookup("f.svc.internal", "A").Values[0]; v != "10.0.1.10" {
		t.Fatalf("primary should return, got %s", v)
	}
}

func TestMultivalue(t *testing.T) {
	h := &StaticHealth{}
	r := NewResolver(testZone(t), h)
	if n := len(r.Lookup("m.svc.internal", "A").Values); n != 2 {
		t.Fatalf("want 2 values, got %d", n)
	}
	h.SetHealthy("west", false)
	if a := r.Lookup("m.svc.internal", "A"); len(a.Values) != 1 || a.Values[0] != "10.0.1.10" {
		t.Fatalf("unhealthy value returned: %+v", a)
	}
}

func TestValidation(t *testing.T) {
	bad := []Zone{
		{Origin: ""},
		{Origin: "z.", Records: []Record{{Name: "a.other.", Type: "A", Values: []string{"1.1.1.1"}}}},
		{Origin: "z.", Records: []Record{{Name: "a.z.", Type: "A", Values: []string{"::1"}}}},
		{Origin: "z.", Records: []Record{{Name: "a.z.", Type: "A", Values: []string{"1.1.1.1"}, Policy: Weighted}}},
		{Origin: "z.", Records: []Record{{Name: "a.z.", Type: "A", Values: []string{"1.1.1.1"}, HealthCheck: "nope"}}},
		{Origin: "z.", Records: []Record{{Name: "a.z.", Type: "MX", Values: []string{"x"}}}},
	}
	for i := range bad {
		if bad[i].Validate() == nil {
			t.Errorf("case %d should fail", i)
		}
	}
}

func startServer(t *testing.T, r *Resolver) (addr string) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: Handler{r}}
	started := make(chan struct{})
	srv.NotifyStartedFunc = func() { close(started) }
	go srv.ActivateAndServe()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return pc.LocalAddr().String()
}

func TestOverTheWire(t *testing.T) {
	addr := startServer(t, NewResolver(testZone(t), nil))
	c := new(dns.Client)
	ask := func(name string, typ uint16) *dns.Msg {
		m := new(dns.Msg)
		m.SetQuestion(name, typ)
		in, _, err := c.Exchange(m, addr)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	if in := ask("api.svc.internal.", dns.TypeA); in.Rcode != dns.RcodeSuccess || !in.Authoritative ||
		in.Answer[0].(*dns.A).A.String() != "10.0.1.10" {
		t.Fatalf("A: %v", in)
	}
	if in := ask("missing.svc.internal.", dns.TypeA); in.Rcode != dns.RcodeNameError || len(in.Ns) == 0 {
		t.Fatalf("NXDOMAIN expected: %v", in)
	}
	if in := ask("api.svc.internal.", dns.TypeAAAA); in.Rcode != dns.RcodeSuccess || len(in.Answer) != 0 || len(in.Ns) == 0 {
		t.Fatalf("NODATA expected: %v", in)
	}
	if in := ask("example.com.", dns.TypeA); in.Rcode != dns.RcodeRefused {
		t.Fatalf("out-of-zone must be REFUSED: %v", in)
	}
	if in := ask("svc.internal.", dns.TypeSOA); len(in.Answer) != 1 {
		t.Fatalf("SOA: %v", in)
	}
	if in := ask("txt.svc.internal.", dns.TypeTXT); !strings.Contains(in.Answer[0].String(), "hello") {
		t.Fatalf("TXT: %v", in)
	}
}

func TestProberTCP(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	z := &Zone{Origin: "z.", HealthChecks: map[string]HealthCheck{
		"up":   {Type: "tcp", Target: ln.Addr().String()},
		"down": {Type: "tcp", Target: "127.0.0.1:1"},
	}}
	p := NewProber(z)
	p.CheckOnce()
	if !p.Healthy("up") || p.Healthy("down") {
		t.Fatalf("probe results wrong: up=%v down=%v", p.Healthy("up"), p.Healthy("down"))
	}
	if !p.Healthy("never-probed") {
		t.Fatal("unknown checks count as healthy")
	}
}
