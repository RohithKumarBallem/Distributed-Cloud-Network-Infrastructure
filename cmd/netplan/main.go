// netplan allocates VPC subnets and emits them as a table, JSON, or Terraform variables.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/cidr"
)

func main() {
	vpc := flag.String("vpc", "10.20.0.0/16", "VPC CIDR")
	azs := flag.String("azs", "us-east-1a,us-east-1b,us-east-1c", "comma separated availability zones")
	tiers := flag.String("tiers", "public:24:public,private:22,data:26", "name:prefixlen[:public] list")
	format := flag.String("format", "table", "table | json | tfvars")
	flag.Parse()

	prefix, err := netip.ParsePrefix(*vpc)
	if err != nil {
		log.Fatalf("vpc: %v", err)
	}
	var ts []cidr.Tier
	for _, spec := range strings.Split(*tiers, ",") {
		f := strings.Split(spec, ":")
		if len(f) < 2 {
			log.Fatalf("bad tier %q (want name:prefixlen[:public])", spec)
		}
		n, err := strconv.Atoi(f[1])
		if err != nil {
			log.Fatalf("bad tier %q: %v", spec, err)
		}
		ts = append(ts, cidr.Tier{Name: f[0], PrefixLen: n, Public: len(f) > 2 && f[2] == "public"})
	}
	subs, err := cidr.Plan(prefix, strings.Split(*azs, ","), ts)
	if err != nil {
		log.Fatal(err)
	}

	switch *format {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(subs)
	case "tfvars":
		// Matches the `subnets` variable of terraform/modules/vpc.
		m := map[string]map[string]any{}
		for _, s := range subs {
			m[s.Name] = map[string]any{"cidr": s.CIDR.String(), "az": s.AZ, "tier": s.Tier, "public": s.Public}
		}
		out := map[string]any{"vpc_cidr": prefix.Masked().String(), "subnets": m}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
	default:
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tTIER\tAZ\tCIDR\tPUBLIC\tUSABLE")
		for _, s := range subs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\t%d\n", s.Name, s.Tier, s.AZ, s.CIDR, s.Public, cidr.UsableHosts(s.CIDR))
		}
		_ = tw.Flush()
	}
}
