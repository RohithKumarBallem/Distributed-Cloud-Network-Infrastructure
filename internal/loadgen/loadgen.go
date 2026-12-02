// Package loadgen drives many concurrent client connections against an endpoint.
package loadgen

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Options configures Run.
type Options struct {
	URL         string
	Connections int           // concurrent workers, each with its own keep-alive connection
	Duration    time.Duration // stop after this long (0 = use Requests)
	Requests    int           // total requests across workers (0 = use Duration)
	Timeout     time.Duration
}

// Report summarises a run.
type Report struct {
	Requests  int64
	Errors    int64
	Status    map[int]int64
	Elapsed   time.Duration
	Latencies []time.Duration // sorted
}

// Percentile returns the p-th percentile latency (0-100).
func (r *Report) Percentile(p float64) time.Duration {
	if len(r.Latencies) == 0 {
		return 0
	}
	i := int(float64(len(r.Latencies)-1) * p / 100)
	return r.Latencies[i]
}

func (r *Report) String() string {
	return fmt.Sprintf("requests=%d errors=%d elapsed=%s p50=%s p95=%s p99=%s status=%v",
		r.Requests, r.Errors, r.Elapsed.Round(time.Millisecond), r.Percentile(50), r.Percentile(95), r.Percentile(99), r.Status)
}

// Run executes the load and returns a report.
func Run(ctx context.Context, o Options) (*Report, error) {
	if o.Connections < 1 {
		return nil, fmt.Errorf("loadgen: connections must be >= 1")
	}
	if o.Duration == 0 && o.Requests == 0 {
		return nil, fmt.Errorf("loadgen: set a duration or a request count")
	}
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Second
	}
	if o.Duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Duration)
		defer cancel()
	}
	var (
		sent, errs atomic.Int64
		mu         sync.Mutex
		status     = map[int]int64{}
		lats       []time.Duration
		wg         sync.WaitGroup
	)
	start := time.Now()
	for w := 0; w < o.Connections; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr := &http.Transport{MaxIdleConns: 1, MaxIdleConnsPerHost: 1, MaxConnsPerHost: 1}
			defer tr.CloseIdleConnections()
			cl := &http.Client{Transport: tr, Timeout: o.Timeout}
			var local []time.Duration
			localStatus := map[int]int64{}
			for ctx.Err() == nil {
				if o.Requests > 0 && sent.Add(1) > int64(o.Requests) {
					break
				} else if o.Requests == 0 {
					sent.Add(1)
				}
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, o.URL, nil)
				t0 := time.Now()
				resp, err := cl.Do(req)
				if err != nil {
					if ctx.Err() == nil {
						errs.Add(1)
					} else {
						sent.Add(-1)
					}
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				local = append(local, time.Since(t0))
				localStatus[resp.StatusCode]++
			}
			mu.Lock()
			lats = append(lats, local...)
			for k, v := range localStatus {
				status[k] += v
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
	n := int64(len(lats)) + errs.Load()
	return &Report{Requests: n, Errors: errs.Load(), Status: status, Elapsed: time.Since(start), Latencies: lats}, nil
}

// Hold opens n TCP connections to addr and keeps them open until ctx ends; it
// returns how many were established. It checks that a listener (or the whole
// path to it) accepts a given number of simultaneous connections.
func Hold(ctx context.Context, addr string, n int) (int, error) {
	var (
		mu    sync.Mutex
		conns []net.Conn
		wg    sync.WaitGroup
	)
	sem := make(chan struct{}, 256)
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			d := net.Dialer{Timeout: 5 * time.Second}
			c, err := d.DialContext(ctx, "tcp", addr)
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}()
	}
	wg.Wait()
	established := len(conns)
	<-ctx.Done()
	for _, c := range conns {
		_ = c.Close()
	}
	return established, nil
}
