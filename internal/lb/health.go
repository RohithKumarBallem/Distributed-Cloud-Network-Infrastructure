package lb

import (
	"context"
	"net/http"
	"time"
)

// Checker actively probes backends over HTTP and flips their health flag.
// A backend needs `Rise` consecutive successes to come back and `Fall`
// consecutive failures to be marked down.
type Checker struct {
	Pool     *Pool
	Path     string
	Interval time.Duration
	Timeout  time.Duration
	Rise     int
	Fall     int
	Client   *http.Client

	state map[*Backend]*probeState
}

type probeState struct{ ok, bad int }

func (c *Checker) defaults() {
	if c.Path == "" {
		c.Path = "/healthz"
	}
	if c.Interval == 0 {
		c.Interval = 2 * time.Second
	}
	if c.Timeout == 0 {
		c.Timeout = time.Second
	}
	if c.Rise == 0 {
		c.Rise = 2
	}
	if c.Fall == 0 {
		c.Fall = 3
	}
	if c.Client == nil {
		c.Client = &http.Client{Timeout: c.Timeout}
	}
	if c.state == nil {
		c.state = map[*Backend]*probeState{}
	}
}

// CheckOnce probes every backend once, concurrently.
func (c *Checker) CheckOnce(ctx context.Context) {
	c.defaults()
	bs := c.Pool.Snapshot()
	res := make(chan struct {
		b  *Backend
		ok bool
	}, len(bs))
	for _, b := range bs {
		go func(b *Backend) {
			res <- struct {
				b  *Backend
				ok bool
			}{b, c.probe(ctx, b)}
		}(b)
	}
	for range bs {
		r := <-res
		st := c.state[r.b]
		if st == nil {
			st = &probeState{}
			c.state[r.b] = st
		}
		if r.ok {
			st.ok++
			st.bad = 0
			if st.ok >= c.Rise {
				r.b.SetHealthy(true)
			}
		} else {
			st.bad++
			st.ok = 0
			if st.bad >= c.Fall {
				r.b.SetHealthy(false)
			}
		}
	}
}

func (c *Checker) probe(ctx context.Context, b *Backend) bool {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.URL.String()+c.Path, nil)
	if err != nil {
		return false
	}
	resp, err := c.Client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

// Run probes until ctx is cancelled.
func (c *Checker) Run(ctx context.Context) {
	c.defaults()
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	for {
		c.CheckOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
