// Package cidr plans non-overlapping VPC subnets across availability zones.
package cidr

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
)

// Tier describes one class of subnet (public, private, data...) that gets one
// subnet per availability zone.
type Tier struct {
	Name string `json:"name"`
	// PrefixLen is the subnet size, e.g. 24 for a /24.
	PrefixLen int  `json:"prefix_len"`
	Public    bool `json:"public"`
}

// Subnet is one planned subnet.
type Subnet struct {
	Name   string       `json:"name"`
	Tier   string       `json:"tier"`
	AZ     string       `json:"az"`
	CIDR   netip.Prefix `json:"cidr"`
	Public bool         `json:"public"`
}

// Plan allocates one subnet per (tier, AZ) from vpc. Larger subnets are placed
// first so alignment never wastes space; the result is deterministic.
func Plan(vpc netip.Prefix, azs []string, tiers []Tier) ([]Subnet, error) {
	if !vpc.IsValid() || !vpc.Addr().Is4() {
		return nil, errors.New("cidr: VPC must be a valid IPv4 prefix")
	}
	if vpc.Bits() < 16 || vpc.Bits() > 28 {
		return nil, fmt.Errorf("cidr: VPC prefix /%d outside AWS limits (/16../28)", vpc.Bits())
	}
	if len(azs) == 0 || len(tiers) == 0 {
		return nil, errors.New("cidr: need at least one AZ and one tier")
	}
	vpc = vpc.Masked()

	type req struct {
		tier Tier
		az   string
		idx  int
	}
	var reqs []req
	seen := map[string]bool{}
	for _, t := range tiers {
		if seen[t.Name] {
			return nil, fmt.Errorf("cidr: duplicate tier %q", t.Name)
		}
		seen[t.Name] = true
		// AWS subnets must be between /16 and /28.
		if t.PrefixLen < vpc.Bits() || t.PrefixLen > 28 {
			return nil, fmt.Errorf("cidr: tier %q prefix /%d does not fit VPC /%d", t.Name, t.PrefixLen, vpc.Bits())
		}
		for i, az := range azs {
			reqs = append(reqs, req{t, az, i})
		}
	}
	sort.SliceStable(reqs, func(i, j int) bool { return reqs[i].tier.PrefixLen < reqs[j].tier.PrefixLen })

	next := vpc.Addr()
	end := lastAddr(vpc)
	var out []Subnet
	for _, r := range reqs {
		start := alignUp(next, r.tier.PrefixLen)
		if !start.IsValid() || !vpc.Contains(start) {
			return nil, fmt.Errorf("cidr: VPC %s exhausted while placing %s/%s", vpc, r.tier.Name, r.az)
		}
		p := netip.PrefixFrom(start, r.tier.PrefixLen)
		if last := lastAddr(p); last.Compare(end) > 0 {
			return nil, fmt.Errorf("cidr: VPC %s exhausted while placing %s/%s", vpc, r.tier.Name, r.az)
		}
		out = append(out, Subnet{
			Name: fmt.Sprintf("%s-%s", r.tier.Name, r.az), Tier: r.tier.Name, AZ: r.az, CIDR: p, Public: r.tier.Public,
		})
		next = lastAddr(p).Next()
		if !next.IsValid() {
			next = end.Next()
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CIDR.Addr().Compare(out[j].CIDR.Addr()) < 0 })
	return out, nil
}

// Overlaps reports the first overlapping pair in subnets, if any.
func Overlaps(subnets []Subnet) (a, b Subnet, found bool) {
	for i := range subnets {
		for j := i + 1; j < len(subnets); j++ {
			if subnets[i].CIDR.Overlaps(subnets[j].CIDR) {
				return subnets[i], subnets[j], true
			}
		}
	}
	return Subnet{}, Subnet{}, false
}

// UsableHosts is the number of addresses AWS lets you use (it reserves 5 per subnet).
func UsableHosts(p netip.Prefix) int {
	n := 1 << (32 - p.Bits())
	if n < 5 {
		return 0
	}
	return n - 5
}

func alignUp(a netip.Addr, bits int) netip.Addr {
	v := toU32(a)
	size := uint64(1) << (32 - bits)
	aligned := (uint64(v) + size - 1) / size * size
	if aligned > 0xFFFFFFFF {
		return netip.Addr{}
	}
	return fromU32(uint32(aligned))
}

func lastAddr(p netip.Prefix) netip.Addr {
	v := uint64(toU32(p.Masked().Addr())) + (uint64(1) << (32 - p.Bits())) - 1
	return fromU32(uint32(v))
}

func toU32(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func fromU32(v uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}
