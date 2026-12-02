package router

import "testing"

func table(t *testing.T) *Table {
	t.Helper()
	tb, err := NewTable([]Route{
		{Name: "default", PathPrefix: "/", Upstream: "web"},
		{Name: "api", PathPrefix: "/api", Upstream: "api", StripPrefix: true},
		{Name: "api-v2", PathPrefix: "/api/v2", Upstream: "api-v2"},
		{Name: "admin-host", Host: "admin.example.com", PathPrefix: "/", Upstream: "admin"},
		{Name: "tenant", Host: "*.example.com", PathPrefix: "/", Upstream: "tenant"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestMatchPrecedence(t *testing.T) {
	tb := table(t)
	cases := []struct{ host, path, want string }{
		{"example.org", "/", "web"},
		{"example.org", "/api/users", "api"},
		{"example.org", "/api/v2/users", "api-v2"},
		{"example.org", "/apix", "web"}, // prefix must end on a path boundary
		{"admin.example.com", "/api/x", "admin"},
		{"shop.example.com:8443", "/", "tenant"},
		{"EXAMPLE.org", "/api", "api"},
	}
	for _, c := range cases {
		r, ok := tb.Match(c.host, c.path)
		if !ok || r.Upstream != c.want {
			t.Errorf("%s%s: got %q ok=%v, want %q", c.host, c.path, r.Upstream, ok, c.want)
		}
	}
}

func TestWildcardDoesNotMatchApex(t *testing.T) {
	tb, _ := NewTable([]Route{{Name: "w", Host: "*.example.com", PathPrefix: "/", Upstream: "w"}})
	if _, ok := tb.Match("example.com", "/"); ok {
		t.Fatal("wildcard must not match the apex domain")
	}
}

func TestRewrite(t *testing.T) {
	r := Route{PathPrefix: "/api", StripPrefix: true}
	for in, want := range map[string]string{"/api": "/", "/api/": "/", "/api/users": "/users"} {
		if got := Rewrite(r, in); got != want {
			t.Errorf("Rewrite(%q)=%q want %q", in, got, want)
		}
	}
	if got := Rewrite(Route{PathPrefix: "/api"}, "/api/x"); got != "/api/x" {
		t.Errorf("no strip: %q", got)
	}
}

func TestNewTableValidation(t *testing.T) {
	if _, err := NewTable([]Route{{Name: "x", PathPrefix: "/"}}); err == nil {
		t.Error("missing upstream must fail")
	}
	if _, err := NewTable([]Route{{Name: "x", PathPrefix: "api", Upstream: "u"}}); err == nil {
		t.Error("prefix without slash must fail")
	}
}
