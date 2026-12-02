package cidr

import (
	"net/netip"
	"testing"
)

var tiers = []Tier{
	{Name: "public", PrefixLen: 24, Public: true},
	{Name: "private", PrefixLen: 22},
	{Name: "data", PrefixLen: 26},
}

func TestPlanNoOverlapAndContained(t *testing.T) {
	vpc := netip.MustParsePrefix("10.20.0.0/16")
	subs, err := Plan(vpc, []string{"a", "b", "c"}, tiers)
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 9 {
		t.Fatalf("want 9 subnets, got %d", len(subs))
	}
	if a, b, bad := Overlaps(subs); bad {
		t.Fatalf("overlap: %v %v", a.CIDR, b.CIDR)
	}
	for _, s := range subs {
		if !vpc.Contains(s.CIDR.Addr()) || s.CIDR.Masked() != s.CIDR {
			t.Errorf("%s not aligned/contained: %s", s.Name, s.CIDR)
		}
	}
}

func TestPlanDeterministic(t *testing.T) {
	vpc := netip.MustParsePrefix("10.0.0.0/16")
	a, _ := Plan(vpc, []string{"a", "b"}, tiers)
	b, _ := Plan(vpc, []string{"a", "b"}, tiers)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("plan not deterministic at %d", i)
		}
	}
}

func TestPlanExhaustion(t *testing.T) {
	_, err := Plan(netip.MustParsePrefix("10.0.0.0/24"), []string{"a", "b"}, []Tier{{Name: "x", PrefixLen: 25}, {Name: "y", PrefixLen: 25}})
	if err == nil {
		t.Fatal("expected exhaustion error")
	}
}

func TestPlanValidation(t *testing.T) {
	cases := []struct {
		name string
		vpc  string
		azs  []string
		ts   []Tier
	}{
		{"too big prefix", "10.0.0.0/8", []string{"a"}, tiers},
		{"no azs", "10.0.0.0/16", nil, tiers},
		{"tier larger than vpc", "10.0.0.0/20", []string{"a"}, []Tier{{Name: "x", PrefixLen: 16}}},
		{"tier smaller than /28", "10.0.0.0/16", []string{"a"}, []Tier{{Name: "x", PrefixLen: 30}}},
		{"duplicate tier", "10.0.0.0/16", []string{"a"}, []Tier{{Name: "x", PrefixLen: 24}, {Name: "x", PrefixLen: 24}}},
	}
	for _, c := range cases {
		if _, err := Plan(netip.MustParsePrefix(c.vpc), c.azs, c.ts); err == nil {
			t.Errorf("%s: expected error", c.name)
		}
	}
}

func TestUsableHosts(t *testing.T) {
	if got := UsableHosts(netip.MustParsePrefix("10.0.0.0/24")); got != 251 {
		t.Fatalf("got %d", got)
	}
	if got := UsableHosts(netip.MustParsePrefix("10.0.0.0/28")); got != 11 {
		t.Fatalf("got %d", got)
	}
}
