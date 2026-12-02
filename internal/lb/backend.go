// Package lb implements backend pools, load-balancing algorithms and health checking.
package lb

import (
	"net/url"
	"sync/atomic"
	"time"
)

// Backend is one upstream node. All counters are safe for concurrent use.
type Backend struct {
	Name   string
	URL    *url.URL
	Weight int

	healthy   atomic.Bool
	active    atomic.Int64 // in-flight requests
	failures  atomic.Int64 // consecutive passive failures
	ejectedTo atomic.Int64 // unix nano until which the backend is ejected
	total     atomic.Int64
}

// NewBackend returns a healthy backend. Weight below 1 is treated as 1.
func NewBackend(name, rawURL string, weight int) (*Backend, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if weight < 1 {
		weight = 1
	}
	b := &Backend{Name: name, URL: u, Weight: weight}
	b.healthy.Store(true)
	return b, nil
}

func (b *Backend) SetHealthy(v bool) { b.healthy.Store(v) }
func (b *Backend) Active() int64     { return b.active.Load() }
func (b *Backend) Total() int64      { return b.total.Load() }

// Acquire marks a request as in flight; the returned func must be called when it ends.
func (b *Backend) Acquire() (release func()) {
	b.active.Add(1)
	b.total.Add(1)
	return func() { b.active.Add(-1) }
}

// Available reports whether the backend may receive traffic now: it must pass
// active health checks and not be ejected by the passive circuit breaker.
func (b *Backend) Available(now time.Time) bool {
	return b.healthy.Load() && now.UnixNano() >= b.ejectedTo.Load()
}

// ReportResult feeds the passive circuit breaker. After `threshold` consecutive
// failures the backend is ejected for `cooldown`.
func (b *Backend) ReportResult(ok bool, threshold int, cooldown time.Duration, now time.Time) {
	if ok {
		b.failures.Store(0)
		return
	}
	if b.failures.Add(1) >= int64(threshold) {
		b.ejectedTo.Store(now.Add(cooldown).UnixNano())
		b.failures.Store(0)
	}
}
