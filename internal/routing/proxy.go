package routing

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

type Proxy struct {
	table    atomic.Pointer[Table]
	upstream *httputil.ReverseProxy
}

type backendKey struct{}

func NewProxy(logger *slog.Logger) *Proxy {
	transport := &http.Transport{
		// Deliberately ignore HTTP_PROXY: Service IPs must stay in the cluster.
		DialContext:  (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns: 128, MaxIdleConnsPerHost: 16, IdleConnTimeout: 60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second, MaxResponseHeaderBytes: 256 << 10,
	}
	p := &Proxy{}
	p.upstream = &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			target := r.In.Context().Value(backendKey{}).(string)
			r.SetURL(&url.URL{Scheme: "http", Host: target})
			r.Out.Host = r.In.Host
			for h := range r.Out.Header {
				if strings.HasPrefix(strings.ToLower(h), "x-forwarded-") || strings.EqualFold(h, "X-Real-IP") ||
					strings.EqualFold(h, "X-Original-URL") || strings.EqualFold(h, "X-Rewrite-URL") {
					r.Out.Header.Del(h)
				}
			}
			// The data listener is pod-loopback only. The edge must overwrite
			// these headers before sending traffic through the private visitor.
			if values := r.In.Header.Values("X-Forwarded-For"); len(values) == 1 {
				if ip, err := netip.ParseAddr(values[0]); err == nil && ip.Zone() == "" {
					r.Out.Header.Set("X-Forwarded-For", ip.Unmap().String())
				}
			}
			if values := r.In.Header.Values("X-Forwarded-Proto"); len(values) == 1 && (values[0] == "http" || values[0] == "https") {
				r.Out.Header.Set("X-Forwarded-Proto", values[0])
			}
			r.Out.Header.Set("X-Forwarded-Host", r.Out.Host)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			logger.Warn("upstream request failed", "host", r.Host, "backend", r.Context().Value(backendKey{}), "error", err)
			http.Error(w, "Bad gateway", http.StatusBadGateway)
		},
	}
	return p
}

func (p *Proxy) Update(table *Table) { p.table.Store(table) }

// PlainHTTP is used only on the separate loopback listener for frps HTTP.
// Never infer the listener from client-supplied forwarding headers.
func (p *Proxy) PlainHTTP(redirect bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "http")
		r.Header.Del("X-Forwarded-For")
		p.serve(w, r, redirect)
	})
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.serve(w, r, false)
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request, redirect bool) {
	// This is an origin reverse proxy, not a forward proxy or a TCP relay.
	if r.Method == http.MethodConnect || r.URL.IsAbs() || !validPath(r.URL.Path) {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	escaped := strings.ToLower(r.URL.EscapedPath())
	if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%5c") || strings.Contains(escaped, "%25") {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	table := p.table.Load()
	if table == nil {
		http.Error(w, "Routes not ready", http.StatusServiceUnavailable)
		return
	}
	host := hostFromAuthority(r.Host)
	route, ok := table.match(host, r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if redirect {
		w.Header().Set("Location", "https://"+host+r.URL.RequestURI())
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	if route.backend == "" {
		http.Error(w, "Route unavailable", http.StatusServiceUnavailable)
		return
	}
	p.upstream.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), backendKey{}, route.backend)))
}
