// dnsd is an authoritative DNS server with Route 53 style routing policies.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/dnsserver"
)

func main() {
	zonePath := flag.String("zone", "configs/zone.json", "zone file")
	addr := flag.String("listen", ":5300", "UDP+TCP listen address")
	probe := flag.Duration("probe", 5*time.Second, "health-check interval (0 disables probing)")
	check := flag.Bool("check", false, "validate the zone and exit")
	flag.Parse()

	z, err := dnsserver.LoadZone(*zonePath)
	if err != nil {
		log.Fatalf("zone: %v", err)
	}
	if *check {
		log.Printf("zone %s ok: %d records, %d health checks", z.Origin, len(z.Records), len(z.HealthChecks))
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var health dnsserver.Health = &dnsserver.StaticHealth{}
	if *probe > 0 {
		p := dnsserver.NewProber(z)
		go p.Run(ctx, *probe)
		health = p
	}
	log.Printf("dnsd serving %s on %s", z.Origin, *addr)
	if err := dnsserver.Serve(ctx, *addr, dnsserver.Handler{R: dnsserver.NewResolver(z, health)}); err != nil {
		log.Fatal(err)
	}
}
