package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"sort"
	"sync"
	"time"

	"golang.org/x/net/netutil"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/lb"
	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/router"
)

type ctxKey int

const routeKey ctxKey = 0

type upstream struct {
	name     string
	pool     *lb.Pool
	balancer lb.Balancer
	checker  *lb.Checker
	eject    int
	cooldown time.Duration
}

// Edge is an http.Handler that fronts a set of upstream pools.
type Edge struct {
	cfg       *Config
	table     *router.Table
	upstreams map[string]*upstream
	rp        *httputil.ReverseProxy
	base      http.RoundTripper
}

// New builds an Edge from a validated config. base may be nil (a tuned
// transport is used); tests pass their own.
func New(cfg *Config, base http.RoundTripper) (*Edge, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	table, err := router.NewTable(cfg.Routes)
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = &http.Transport{
			MaxIdleConns:        1024,
			MaxIdleConnsPerHost: 256,
			IdleConnTimeout:     90 * time.Second,
			DialContext:         (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:   false,
		}
	}
	e := &Edge{cfg: cfg, table: table, upstreams: map[string]*upstream{}, base: base}
	for name, uc := range cfg.Upstreams {
		pool := lb.NewPool()
		for _, bc := range uc.Backends {
			b, err := lb.NewBackend(bc.Name, bc.URL, bc.Weight)
			if err != nil {
				return nil, err
			}
			pool.Add(b)
		}
		bal, err := lb.NewBalancer(uc.Algorithm, pool)
		if err != nil {
			return nil, err
		}
		u := &upstream{name: name, pool: pool, balancer: bal, eject: uc.EjectAfter, cooldown: time.Duration(uc.Cooldown)}
		if u.eject == 0 {
			u.eject = 3
		}
		if u.cooldown == 0 {
			u.cooldown = 10 * time.Second
		}
		if uc.Health.Path != "" {
			u.checker = &lb.Checker{Pool: pool, Path: uc.Health.Path, Interval: time.Duration(uc.Health.Interval),
				Timeout: time.Duration(uc.Health.Timeout), Rise: uc.Health.Rise, Fall: uc.Health.Fall}
		}
		e.upstreams[name] = u
	}
	e.rp = &httputil.ReverseProxy{
		Director:      func(*http.Request) {},
		Transport:     roundTripper{e},
		FlushInterval: -1,
		ErrorHandler:  errorHandler,
	}
	return e, nil
}

// StartHealthChecks runs the active checkers until ctx is cancelled.
func (e *Edge) StartHealthChecks(ctx context.Context) {
	for _, u := range e.upstreams {
		if u.checker != nil {
			go u.checker.Run(ctx)
		}
	}
}

func (e *Edge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/_edge/healthz":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	case "/_edge/metrics":
		e.serveMetrics(w)
		return
	}
	route, ok := e.table.MatchRequest(r)
	if !ok {
		http.Error(w, "no route", http.StatusNotFound)
		return
	}
	r.URL.Path = router.Rewrite(route, r.URL.Path)
	if r.URL.RawPath != "" {
		r.URL.RawPath = ""
	}
	e.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routeKey, route)))
}

func errorHandler(w http.ResponseWriter, _ *http.Request, err error) {
	switch {
	case errors.Is(err, lb.ErrNoBackend):
		http.Error(w, "no healthy upstream", http.StatusServiceUnavailable)
	case errors.Is(err, context.Canceled):
		// client went away; nothing useful to write
	default:
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}
}

// roundTripper picks a backend per attempt, so a retry lands on a different node.
type roundTripper struct{ e *Edge }

func isIdempotent(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func (rt roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	route := req.Context().Value(routeKey).(router.Route)
	u := rt.e.upstreams[route.Upstream]
	attempts := 1
	if isIdempotent(req.Method) {
		attempts += rt.e.cfg.Retries
	}
	key, _, _ := net.SplitHostPort(req.RemoteAddr)
	tried := map[*lb.Backend]bool{}
	var lastErr error
	for i := 0; i < attempts; i++ {
		b, err := pick(u, key, tried)
		if err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		tried[b] = true
		out := req.Clone(req.Context())
		out.URL.Scheme = b.URL.Scheme
		out.URL.Host = b.URL.Host
		out.Host = req.Host
		out.Header.Set("X-Forwarded-Host", req.Host)
		if key != "" {
			prior := req.Header.Get("X-Forwarded-For")
			if prior != "" {
				key = prior + ", " + key
			}
			out.Header.Set("X-Forwarded-For", key)
		}
		release := b.Acquire()
		resp, err := rt.e.base.RoundTrip(out)
		if err != nil {
			release()
			b.ReportResult(false, u.eject, u.cooldown, time.Now())
			lastErr = err
			continue
		}
		failed := resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable ||
			resp.StatusCode == http.StatusGatewayTimeout
		b.ReportResult(!failed, u.eject, u.cooldown, time.Now())
		if failed && i < attempts-1 {
			resp.Body.Close()
			release()
			continue
		}
		resp.Header.Set("X-Upstream", b.Name)
		resp.Body = &releasingBody{ReadCloser: resp.Body, release: release}
		return resp, nil
	}
	return nil, lastErr
}

// pick asks the balancer for a backend not yet tried in this request.
func pick(u *upstream, key string, tried map[*lb.Backend]bool) (*lb.Backend, error) {
	for n := 0; n < 2*len(u.pool.Snapshot())+1; n++ {
		b, err := u.balancer.Pick(key)
		if err != nil {
			return nil, err
		}
		if !tried[b] {
			return b, nil
		}
	}
	return nil, lb.ErrNoBackend
}

type releasingBody struct {
	io.ReadCloser
	release func()
	once    sync.Once
}

func (b *releasingBody) Close() error {
	b.once.Do(b.release)
	return b.ReadCloser.Close()
}

// Serve listens on cfg.Listen (honouring MaxConns) and shuts down gracefully when ctx ends.
func (e *Edge) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", e.cfg.Listen)
	if err != nil {
		return err
	}
	return e.ServeListener(ctx, ln)
}

func (e *Edge) ServeListener(ctx context.Context, ln net.Listener) error {
	if e.cfg.MaxConns > 0 {
		ln = netutil.LimitListener(ln, e.cfg.MaxConns)
	}
	hdr := time.Duration(e.cfg.ReadHeaderTimeout)
	if hdr == 0 {
		hdr = 5 * time.Second
	}
	idle := time.Duration(e.cfg.IdleTimeout)
	if idle == 0 {
		idle = 120 * time.Second
	}
	srv := &http.Server{Handler: e, ReadHeaderTimeout: hdr, IdleTimeout: idle}
	e.StartHealthChecks(ctx)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}

type backendStats struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Weight    int    `json:"weight"`
	Available bool   `json:"available"`
	Active    int64  `json:"active"`
	Total     int64  `json:"total"`
}

func (e *Edge) serveMetrics(w http.ResponseWriter) {
	out := map[string][]backendStats{}
	now := time.Now()
	for name, u := range e.upstreams {
		var bs []backendStats
		for _, b := range u.pool.Snapshot() {
			bs = append(bs, backendStats{b.Name, b.URL.String(), b.Weight, b.Available(now), b.Active(), b.Total()})
		}
		sort.Slice(bs, func(i, j int) bool { return bs[i].Name < bs[j].Name })
		out[name] = bs
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
