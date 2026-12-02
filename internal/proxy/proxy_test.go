package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/router"
)

func backend(name string, hits *atomic.Int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		fmt.Fprintf(w, "%s %s xff=%s", name, r.URL.Path, r.Header.Get("X-Forwarded-For"))
	}))
}

func cfgFor(algo string, urls ...string) *Config {
	var bs []BackendConfig
	for i, u := range urls {
		bs = append(bs, BackendConfig{Name: fmt.Sprintf("n%d", i), URL: u, Weight: 1})
	}
	return &Config{
		Retries: 2,
		Upstreams: map[string]UpstreamConfig{
			"web": {Algorithm: algo, Backends: bs, EjectAfter: 2, Cooldown: Duration(time.Minute)},
			"api": {Algorithm: algo, Backends: bs[:1]},
		},
		Routes: []router.Route{
			{Name: "web", PathPrefix: "/", Upstream: "web"},
			{Name: "api", PathPrefix: "/api", Upstream: "api", StripPrefix: true},
		},
	}
}

func get(t *testing.T, h http.Handler, path string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func TestRoutesAndRewrite(t *testing.T) {
	a, b := backend("a", nil), backend("b", nil)
	defer a.Close()
	defer b.Close()
	e, err := New(cfgFor("round_robin", a.URL, b.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, body := get(t, e, "/api/users")
	if res.StatusCode != 200 || !strings.HasPrefix(body, "a /users") {
		t.Fatalf("api route/strip failed: %d %q", res.StatusCode, body)
	}
	if res.Header.Get("X-Upstream") != "n0" {
		t.Fatalf("missing X-Upstream: %v", res.Header)
	}
	_, body = get(t, e, "/index.html")
	if !strings.Contains(body, "/index.html") {
		t.Fatalf("web route failed: %q", body)
	}
	if !strings.Contains(body, "xff=203.0.113.9") {
		t.Fatalf("X-Forwarded-For not set: %q", body)
	}
}

func TestNoRoute(t *testing.T) {
	a := backend("a", nil)
	defer a.Close()
	c := cfgFor("round_robin", a.URL)
	c.Routes = c.Routes[1:] // only /api
	e, _ := New(c, nil)
	if res, _ := get(t, e, "/other"); res.StatusCode != 404 {
		t.Fatalf("want 404 got %d", res.StatusCode)
	}
}

func TestBalancesAcrossBackends(t *testing.T) {
	var h [3]atomic.Int64
	var urls []string
	for i := range h {
		s := backend(fmt.Sprint(i), &h[i])
		defer s.Close()
		urls = append(urls, s.URL)
	}
	e, _ := New(cfgFor("round_robin", urls...), nil)
	for i := 0; i < 90; i++ {
		get(t, e, "/")
	}
	for i := range h {
		if h[i].Load() != 30 {
			t.Fatalf("backend %d got %d, want 30", i, h[i].Load())
		}
	}
}

func TestRetryOnDeadBackendAndPassiveEjection(t *testing.T) {
	var live atomic.Int64
	good := backend("good", &live)
	defer good.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close() // connection refused

	e, _ := New(cfgFor("round_robin", deadURL, good.URL), nil)
	for i := 0; i < 20; i++ {
		res, body := get(t, e, "/")
		if res.StatusCode != 200 || !strings.HasPrefix(body, "good") {
			t.Fatalf("request %d not served by good backend: %d %q", i, res.StatusCode, body)
		}
	}
	// after EjectAfter=2 failures the dead node must stop being tried
	var deadTotal int64
	for _, b := range e.upstreams["web"].pool.Snapshot() {
		if b.URL.String() == deadURL {
			deadTotal = b.Total()
		}
	}
	if deadTotal > 3 {
		t.Fatalf("dead backend was attempted %d times; passive ejection did not kick in", deadTotal)
	}
}

func TestPostIsNotRetried(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	good := backend("good", nil)
	defer good.Close()
	e, _ := New(cfgFor("round_robin", deadURL, good.URL), nil)
	req := httptest.NewRequest("POST", "/", strings.NewReader("x"))
	req.RemoteAddr = "203.0.113.9:1"
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req) // first pick is the dead node; a POST must fail rather than be replayed
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("want 502 for non-idempotent request on dead node, got %d", rec.Code)
	}
}

func TestAllDownReturns503(t *testing.T) {
	a := backend("a", nil)
	defer a.Close()
	e, _ := New(cfgFor("round_robin", a.URL), nil)
	for _, b := range e.upstreams["web"].pool.Snapshot() {
		b.SetHealthy(false)
	}
	if res, _ := get(t, e, "/"); res.StatusCode != 503 {
		t.Fatalf("want 503 got %d", res.StatusCode)
	}
}

func TestBackend5xxIsRetried(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 503) }))
	defer bad.Close()
	good := backend("good", nil)
	defer good.Close()
	e, _ := New(cfgFor("round_robin", bad.URL, good.URL), nil)
	for i := 0; i < 6; i++ {
		if res, body := get(t, e, "/"); res.StatusCode != 200 || !strings.HasPrefix(body, "good") {
			t.Fatalf("iteration %d: %d %q", i, res.StatusCode, body)
		}
	}
}

func TestMetricsAndHealthEndpoints(t *testing.T) {
	a := backend("a", nil)
	defer a.Close()
	e, _ := New(cfgFor("least_connections", a.URL), nil)
	get(t, e, "/")
	if res, _ := get(t, e, "/_edge/healthz"); res.StatusCode != 200 {
		t.Fatal("healthz")
	}
	_, body := get(t, e, "/_edge/metrics")
	if !strings.Contains(body, `"total":1`) {
		t.Fatalf("metrics: %s", body)
	}
}

// Many simultaneous client connections go through a real listener with a cap.
func TestConcurrentConnectionsWithLimit(t *testing.T) {
	var h atomic.Int64
	a := backend("a", &h)
	defer a.Close()
	c := cfgFor("least_connections", a.URL)
	c.MaxConns = 64
	e, _ := New(c, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.ServeListener(ctx, ln) }()

	var wg sync.WaitGroup
	var failed atomic.Int64
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cl := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			resp, err := cl.Get("http://" + ln.Addr().String() + "/")
			if err != nil {
				failed.Add(1)
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	cancel()
	<-done
	if failed.Load() != 0 || h.Load() != 200 {
		t.Fatalf("failed=%d backend hits=%d", failed.Load(), h.Load())
	}
}

func TestConfigValidation(t *testing.T) {
	c := cfgFor("round_robin", "http://x:1")
	c.Routes = append(c.Routes, router.Route{Name: "bad", PathPrefix: "/z", Upstream: "missing"})
	if err := c.Validate(); err == nil {
		t.Fatal("unknown upstream must fail validation")
	}
	if _, err := New(&Config{}, nil); err == nil {
		t.Fatal("empty config must fail")
	}
}
