// Package dnsserver is a small authoritative DNS server that reproduces the Route 53
// routing policies used by this project (simple, weighted, failover, multivalue)
// with health-check aware answers. It lets the DNS layer be run and tested locally.
package dnsserver

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// Routing policies.
const (
	Simple     = "simple"
	Weighted   = "weighted"
	Failover   = "failover"
	Multivalue = "multivalue"
)

// Record is one record in a record set. Records sharing (Name, Type) and carrying
// different SetIDs form a routing-policy record set, exactly as in Route 53.
type Record struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // A, AAAA, CNAME, TXT
	TTL         uint32   `json:"ttl"`
	Values      []string `json:"values"`
	Policy      string   `json:"policy,omitempty"`
	SetID       string   `json:"set_id,omitempty"`
	Weight      int      `json:"weight,omitempty"`
	Failover    string   `json:"failover,omitempty"` // primary | secondary
	HealthCheck string   `json:"health_check,omitempty"`
}

// HealthCheck describes how a target is probed.
type HealthCheck struct {
	Type     string   `json:"type"` // tcp | http
	Target   string   `json:"target"`
	Path     string   `json:"path,omitempty"`
	Interval Duration `json:"interval,omitempty"`
}

type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

// Zone is a parsed, validated zone.
type Zone struct {
	Origin       string                 `json:"origin"` // fully-qualified, e.g. "svc.internal."
	NS           string                 `json:"ns"`
	Serial       uint32                 `json:"serial"`
	Records      []Record               `json:"records"`
	HealthChecks map[string]HealthCheck `json:"health_checks"`
}

// LoadZone reads a zone file.
func LoadZone(path string) (*Zone, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var z Zone
	if err := json.Unmarshal(raw, &z); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &z, z.Validate()
}

func fqdn(s string) string {
	s = strings.ToLower(s)
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// Validate normalises names and checks every record.
func (z *Zone) Validate() error {
	if z.Origin == "" {
		return fmt.Errorf("zone origin is required")
	}
	z.Origin = fqdn(z.Origin)
	if z.NS == "" {
		z.NS = "ns1." + z.Origin
	}
	z.NS = fqdn(z.NS)
	if z.Serial == 0 {
		z.Serial = 1
	}
	seenSet := map[string]bool{}
	for i := range z.Records {
		r := &z.Records[i]
		r.Name = fqdn(r.Name)
		r.Type = strings.ToUpper(r.Type)
		if !strings.HasSuffix(r.Name, z.Origin) {
			return fmt.Errorf("record %q is outside zone %q", r.Name, z.Origin)
		}
		if len(r.Values) == 0 {
			return fmt.Errorf("record %q has no values", r.Name)
		}
		if r.TTL == 0 {
			r.TTL = 60
		}
		if r.Policy == "" {
			r.Policy = Simple
		}
		switch r.Type {
		case "A", "AAAA":
			for _, v := range r.Values {
				a, err := netip.ParseAddr(v)
				if err != nil || (r.Type == "A") != a.Is4() {
					return fmt.Errorf("record %q: %q is not a valid %s value", r.Name, v, r.Type)
				}
			}
		case "CNAME":
			if len(r.Values) != 1 {
				return fmt.Errorf("record %q: CNAME takes exactly one value", r.Name)
			}
			r.Values[0] = fqdn(r.Values[0])
		case "TXT":
		default:
			return fmt.Errorf("record %q: unsupported type %q", r.Name, r.Type)
		}
		switch r.Policy {
		case Simple:
		case Weighted:
			if r.SetID == "" || r.Weight < 0 {
				return fmt.Errorf("weighted record %q needs a set_id and weight >= 0", r.Name)
			}
		case Failover:
			if r.SetID == "" || (r.Failover != "primary" && r.Failover != "secondary") {
				return fmt.Errorf("failover record %q needs a set_id and failover primary|secondary", r.Name)
			}
		case Multivalue:
			if r.SetID == "" {
				return fmt.Errorf("multivalue record %q needs a set_id", r.Name)
			}
		default:
			return fmt.Errorf("record %q: unknown policy %q", r.Name, r.Policy)
		}
		if r.Policy != Simple {
			k := r.Name + "|" + r.Type + "|" + r.SetID
			if seenSet[k] {
				return fmt.Errorf("duplicate set_id %q for %s %s", r.SetID, r.Name, r.Type)
			}
			seenSet[k] = true
		}
		if r.HealthCheck != "" {
			if _, ok := z.HealthChecks[r.HealthCheck]; !ok {
				return fmt.Errorf("record %q references unknown health check %q", r.Name, r.HealthCheck)
			}
		}
	}
	return nil
}

// Health reports the current state of named health checks.
type Health interface{ Healthy(id string) bool }

// StaticHealth is a settable Health source (tests, and the default: everything healthy).
type StaticHealth struct {
	mu   sync.RWMutex
	down map[string]bool
}

func (s *StaticHealth) SetHealthy(id string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down == nil {
		s.down = map[string]bool{}
	}
	s.down[id] = !ok
}

func (s *StaticHealth) Healthy(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.down[id]
}

// Resolver answers lookups against a zone.
type Resolver struct {
	Zone   *Zone
	Health Health
	mu     sync.Mutex
	rng    *rand.Rand
}

func NewResolver(z *Zone, h Health) *Resolver {
	if h == nil {
		h = &StaticHealth{}
	}
	return &Resolver{Zone: z, Health: h, rng: rand.New(rand.NewSource(time.Now().UnixNano()))}
}

// Answer is the outcome of Lookup.
type Answer struct {
	Name   string
	Type   string
	TTL    uint32
	Values []string
	// NameExists is true when the name has any record (so an empty answer is NODATA, not NXDOMAIN).
	NameExists bool
}

func (r *Resolver) healthy(rec Record) bool {
	return rec.HealthCheck == "" || r.Health.Healthy(rec.HealthCheck)
}

// Lookup applies the routing policy for (name, type).
func (r *Resolver) Lookup(name, typ string) Answer {
	name, typ = fqdn(name), strings.ToUpper(typ)
	ans := Answer{Name: name, Type: typ}
	var set []Record
	for _, rec := range r.Zone.Records {
		if rec.Name == name {
			ans.NameExists = true
			if rec.Type == typ {
				set = append(set, rec)
			}
		}
	}
	if len(set) == 0 && typ != "CNAME" { // a CNAME answers any type
		for _, rec := range r.Zone.Records {
			if rec.Name == name && rec.Type == "CNAME" {
				set = append(set, rec)
				ans.Type = "CNAME"
			}
		}
	}
	if len(set) == 0 {
		// wildcard: *.zone matches one or more labels below the zone apex
		parts := strings.SplitN(name, ".", 2)
		if len(parts) == 2 {
			wc := "*." + parts[1]
			for _, rec := range r.Zone.Records {
				if rec.Name == wc {
					ans.NameExists = true
					if rec.Type == typ {
						set = append(set, rec)
					}
				}
			}
		}
	}
	if len(set) == 0 {
		return ans
	}
	switch set[0].Policy {
	case Weighted:
		ans = r.weighted(ans, set)
	case Failover:
		ans = r.failover(ans, set)
	case Multivalue:
		ans = r.multivalue(ans, set)
	default:
		ans.TTL = set[0].TTL
		for _, rec := range set {
			ans.Values = append(ans.Values, rec.Values...)
		}
	}
	return ans
}

func (r *Resolver) weighted(ans Answer, set []Record) Answer {
	var pool []Record
	total := 0
	for _, rec := range set {
		if r.healthy(rec) && rec.Weight > 0 {
			pool = append(pool, rec)
			total += rec.Weight
		}
	}
	if len(pool) == 0 { // Route 53: if everything is unhealthy, answer anyway
		pool = set
		for _, rec := range set {
			total += max(rec.Weight, 1)
		}
	}
	r.mu.Lock()
	n := r.rng.Intn(total)
	r.mu.Unlock()
	for _, rec := range pool {
		w := rec.Weight
		if w < 1 {
			w = 1
		}
		if n < w {
			ans.TTL, ans.Values = rec.TTL, rec.Values
			return ans
		}
		n -= w
	}
	return ans
}

func (r *Resolver) failover(ans Answer, set []Record) Answer {
	var primary, secondary *Record
	for i := range set {
		if set[i].Failover == "primary" {
			primary = &set[i]
		} else {
			secondary = &set[i]
		}
	}
	pick := primary
	if primary == nil || !r.healthy(*primary) {
		if secondary != nil {
			pick = secondary
		}
	}
	if pick != nil {
		ans.TTL, ans.Values = pick.TTL, pick.Values
	}
	return ans
}

func (r *Resolver) multivalue(ans Answer, set []Record) Answer {
	for _, rec := range set {
		if r.healthy(rec) {
			ans.TTL = rec.TTL
			ans.Values = append(ans.Values, rec.Values...)
		}
	}
	if len(ans.Values) == 0 { // all unhealthy: return everything rather than nothing
		for _, rec := range set {
			ans.TTL = rec.TTL
			ans.Values = append(ans.Values, rec.Values...)
		}
	}
	if len(ans.Values) > 8 {
		ans.Values = ans.Values[:8]
	}
	return ans
}
