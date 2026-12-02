// Package router maps incoming requests (host + path) to named upstream pools.
package router

import (
	"errors"
	"net/http"
	"sort"
	"strings"
)

// Route sends requests whose host matches Host (empty or "*" = any; a leading
// "*." matches any subdomain) and whose path starts with PathPrefix to Upstream.
type Route struct {
	Name       string `json:"name"`
	Host       string `json:"host,omitempty"`
	PathPrefix string `json:"path_prefix"`
	Upstream   string `json:"upstream"`
	// StripPrefix removes PathPrefix before forwarding.
	StripPrefix bool `json:"strip_prefix,omitempty"`
}

// Table is an immutable, ordered routing table. Matching prefers exact hosts over
// wildcard hosts over any-host, then the longest path prefix.
type Table struct {
	routes []Route
}

// NewTable validates and orders routes.
func NewTable(routes []Route) (*Table, error) {
	rs := make([]Route, len(routes))
	for i, r := range routes {
		if r.Upstream == "" {
			return nil, errors.New("router: route " + r.Name + " has no upstream")
		}
		if r.PathPrefix == "" {
			r.PathPrefix = "/"
		}
		if !strings.HasPrefix(r.PathPrefix, "/") {
			return nil, errors.New("router: route " + r.Name + " path_prefix must start with /")
		}
		r.Host = strings.ToLower(r.Host)
		rs[i] = r
	}
	sort.SliceStable(rs, func(i, j int) bool {
		if hs, ht := hostRank(rs[i].Host), hostRank(rs[j].Host); hs != ht {
			return hs > ht
		}
		return len(rs[i].PathPrefix) > len(rs[j].PathPrefix)
	})
	return &Table{routes: rs}, nil
}

func hostRank(h string) int {
	switch {
	case h == "" || h == "*":
		return 0
	case strings.HasPrefix(h, "*."):
		return 1
	}
	return 2
}

func hostMatches(pattern, host string) bool {
	switch hostRank(pattern) {
	case 0:
		return true
	case 1:
		return strings.HasSuffix(host, pattern[1:]) && len(host) > len(pattern)-1
	}
	return pattern == host
}

func pathMatches(prefix, path string) bool {
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	// "/api" must match "/api" and "/api/x" but not "/apix".
	return prefix == "/" || strings.HasSuffix(prefix, "/") || len(path) == len(prefix) || path[len(prefix)] == '/'
}

// Match returns the best route for a request, or false.
func (t *Table) Match(host, path string) (Route, bool) {
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		host = host[:i]
	}
	host = strings.ToLower(host)
	for _, r := range t.routes {
		if hostMatches(r.Host, host) && pathMatches(r.PathPrefix, path) {
			return r, true
		}
	}
	return Route{}, false
}

// Rewrite returns the path to forward upstream for route r.
func Rewrite(r Route, path string) string {
	if !r.StripPrefix || r.PathPrefix == "/" {
		return path
	}
	p := strings.TrimPrefix(path, strings.TrimSuffix(r.PathPrefix, "/"))
	if p == "" || p[0] != '/' {
		p = "/" + p
	}
	return p
}

// MatchRequest is Match for an *http.Request.
func (t *Table) MatchRequest(r *http.Request) (Route, bool) { return t.Match(r.Host, r.URL.Path) }
