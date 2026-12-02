package loadgen

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunFixedRequests(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	rep, err := Run(context.Background(), Options{URL: srv.URL, Connections: 8, Requests: 400})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Requests != 400 || hits.Load() != 400 || rep.Errors != 0 || rep.Status[200] != 400 {
		t.Fatalf("unexpected: %s hits=%d", rep, hits.Load())
	}
	if rep.Percentile(50) > rep.Percentile(99) {
		t.Fatal("percentiles not monotone")
	}
}

func TestRunDurationAndErrors(t *testing.T) {
	rep, err := Run(context.Background(), Options{URL: "http://127.0.0.1:1/", Connections: 2, Duration: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Errors == 0 || rep.Requests != rep.Errors {
		t.Fatalf("expected only errors: %s", rep)
	}
	if _, err := Run(context.Background(), Options{URL: "x"}); err == nil {
		t.Fatal("zero connections must error")
	}
}

func TestHoldEstablishesManyConnections(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	got, _ := Hold(ctx, ln.Addr().String(), 300)
	if got != 300 {
		t.Fatalf("established %d of 300", got)
	}
}
