// Package proxy is the L7 edge: it routes requests to upstream pools, balances
// across backends, retries idempotent requests, and ejects failing nodes.
package proxy

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/RohithKumarBallem/Distributed-Cloud-Network-Infrastructure/internal/router"
)

type BackendConfig struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Weight int    `json:"weight"`
}

type HealthConfig struct {
	Path     string   `json:"path"`
	Interval Duration `json:"interval"`
	Timeout  Duration `json:"timeout"`
	Rise     int      `json:"rise"`
	Fall     int      `json:"fall"`
}

type UpstreamConfig struct {
	Algorithm string          `json:"algorithm"`
	Backends  []BackendConfig `json:"backends"`
	Health    HealthConfig    `json:"health"`
	// Passive circuit breaker: eject after N consecutive failures for Cooldown.
	EjectAfter int      `json:"eject_after"`
	Cooldown   Duration `json:"cooldown"`
}

type Config struct {
	Listen string `json:"listen"`
	// MaxConns caps simultaneously open client connections (0 = unlimited).
	MaxConns int `json:"max_conns"`
	// Retries is the number of extra attempts for idempotent requests.
	Retries           int                       `json:"retries"`
	ReadHeaderTimeout Duration                  `json:"read_header_timeout"`
	IdleTimeout       Duration                  `json:"idle_timeout"`
	Upstreams         map[string]UpstreamConfig `json:"upstreams"`
	Routes            []router.Route            `json:"routes"`
}

// Duration is a time.Duration that unmarshals from strings like "2s".
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"2s\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// LoadConfig reads and validates a JSON config file.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, c.Validate()
}

// Validate checks that every route points at a defined upstream with backends.
func (c *Config) Validate() error {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.Retries < 0 {
		return fmt.Errorf("retries must be >= 0")
	}
	if len(c.Routes) == 0 {
		return fmt.Errorf("config has no routes")
	}
	for name, u := range c.Upstreams {
		if len(u.Backends) == 0 {
			return fmt.Errorf("upstream %q has no backends", name)
		}
	}
	for _, r := range c.Routes {
		if _, ok := c.Upstreams[r.Upstream]; !ok {
			return fmt.Errorf("route %q references unknown upstream %q", r.Name, r.Upstream)
		}
	}
	return nil
}
