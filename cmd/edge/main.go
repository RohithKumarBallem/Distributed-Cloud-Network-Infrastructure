// edge is the L7 load balancer / reverse proxy.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/proxy"
)

func main() {
	cfgPath := flag.String("config", "configs/edge.json", "path to the edge config")
	check := flag.Bool("check", false, "validate the config and exit")
	flag.Parse()

	cfg, err := proxy.LoadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	edge, err := proxy.New(cfg, nil)
	if err != nil {
		log.Fatalf("edge: %v", err)
	}
	if *check {
		log.Printf("config ok: %d routes, %d upstreams", len(cfg.Routes), len(cfg.Upstreams))
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("edge listening on %s (max_conns=%d)", cfg.Listen, cfg.MaxConns)
	if err := edge.Serve(ctx); err != nil {
		log.Fatal(err)
	}
}
