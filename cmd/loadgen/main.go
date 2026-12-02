// loadgen drives concurrent connections at an endpoint.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/loadgen"
)

func main() {
	url := flag.String("url", "http://127.0.0.1:8080/", "target URL")
	conns := flag.Int("c", 100, "concurrent connections")
	dur := flag.Duration("d", 10*time.Second, "duration")
	reqs := flag.Int("n", 0, "total requests (overrides -d when > 0)")
	hold := flag.String("hold", "", "host:port - hold -c idle TCP connections open for -d instead of sending requests")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *hold != "" {
		hctx, cancel := context.WithTimeout(ctx, *dur)
		defer cancel()
		n, _ := loadgen.Hold(hctx, *hold, *conns)
		fmt.Printf("established %d/%d connections to %s\n", n, *conns, *hold)
		return
	}
	o := loadgen.Options{URL: *url, Connections: *conns, Duration: *dur}
	if *reqs > 0 {
		o.Requests, o.Duration = *reqs, 0
	}
	rep, err := loadgen.Run(ctx, o)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(rep)
}
