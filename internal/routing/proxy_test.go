package routing

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlainRedirect(t *testing.T) {
	p := NewProxy(slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.Update(&Table{byHost: map[string][]route{"demo.example.com": {{path: "/app", backend: "unused"}}}})
	for _, tc := range []struct {
		host, path string
		code       int
		location   string
	}{
		{"Demo.Example.com:80", "/app/a%20b?x=1&x=2", 308, "https://demo.example.com/app/a%20b?x=1&x=2"},
		{"demo.example.com", "/app?", 308, "https://demo.example.com/app?"},
		{"outside.example.net", "/app", 404, ""},
		{"demo.example.com", "/application", 404, ""},
		{"demo.example.com", "//outside.example.net", 400, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, tc.path, nil)
		r.Host = tc.host
		r.Header.Set("X-Forwarded-Host", "other.example.net")
		w := httptest.NewRecorder()
		p.PlainHTTP(true).ServeHTTP(w, r)
		if w.Code != tc.code || w.Header().Get("Location") != tc.location {
			t.Errorf("%s%s: %d %q", tc.host, tc.path, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestProxyForwardsOnlyAllowedHeaders(t *testing.T) {
	type captured struct {
		Host, URI string
		Headers   http.Header
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(captured{Host: r.Host, URI: r.RequestURI, Headers: r.Header})
	}))
	defer up.Close()

	const host = "demo.k8s.example.com"
	p := NewProxy(slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.Update(&Table{byHost: map[string][]route{host: {{path: "/", backend: strings.TrimPrefix(up.URL, "http://")}}}})
	req := httptest.NewRequest(http.MethodGet, "/p?q=uno&x=%2F", nil)
	req.Host = "Demo.K8s.EXAMPLE.COM:443"
	req.Header.Set("Forwarded", "for=1.2.3.4")
	req.Header.Set("X-Real-IP", "1.2.3.4")
	req.Header.Set("X-Forwarded-X", "forged")
	req.Header.Set("X-Original-URL", "/admin")
	req.Header.Set("X-Forwarded-For", "203.0.113.3")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "evil.example")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	var got captured
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("bad response: status=%d body=%s", w.Code, w.Body)
	}
	if got.Host != req.Host || got.URI != req.URL.RequestURI() || got.Headers.Get("X-Forwarded-Host") != req.Host ||
		got.Headers.Get("X-Forwarded-Proto") != "https" || got.Headers.Get("X-Forwarded-For") != "203.0.113.3" {
		t.Fatalf("incorrect forwarded request: %+v", got)
	}
	for _, h := range []string{"Forwarded", "X-Real-IP", "X-Forwarded-X", "X-Original-URL"} {
		if got.Headers.Get(h) != "" {
			t.Errorf("forwarded untrusted %s", h)
		}
	}
}

func TestProxyRejectsAmbiguousRequestsAndSwapsRoutes(t *testing.T) {
	p := NewProxy(slog.New(slog.NewTextHandler(io.Discard, nil)))
	const host = "demo." + zone
	check := func(method, target, authority string, code int) {
		t.Helper()
		r := httptest.NewRequest(method, target, nil)
		r.Host = authority
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != code {
			t.Errorf("%s %s on %q: got %d, want %d", method, target, authority, w.Code, code)
		}
	}
	check("GET", "/", host, 503)
	p.Update(&Table{byHost: map[string][]route{host: {{path: "/"}}}})
	check("GET", "/", host, 503)
	check("GET", "/", "unknown."+zone, 404)
	check("GET", "/", host+":invalid", 404)
	check("GET", "/api/../admin", host, 400)
	check("GET", "/api%2fadmin", host, 400)
	check("GET", "/api%252fadmin", host, 400)
	check("GET", "//admin", host, 400)
	check("GET", "http://evil.example/", host, 400)
	check("CONNECT", host+":443", host, 400)
	p.Update(&Table{})
	check("GET", "/", host, 404)
}
