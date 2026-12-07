// Package gateway enforces the boundary between Traefik's authenticated route and AMTCommander.
package gateway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

type actorKey struct{}

func Actor(r *http.Request) string {
	uid, _ := r.Context().Value(actorKey{}).(string)
	return uid
}

type Access struct {
	Origin    string
	Simulated bool
	Proxies   []netip.Prefix
}

func Prefixes(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range strings.Split(raw, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("invalid trusted proxy CIDR")
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func (a Access) WithIdentity(next http.Handler) http.Handler {
	origin, _ := url.Parse(a.Origin)
	socketOrigin := ""
	if origin != nil && origin.Host != "" {
		scheme := "wss"
		if origin.Scheme == "http" && a.Simulated {
			scheme = "ws"
		}
		socketOrigin = " " + scheme + "://" + origin.Host
	}
	csp := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'" + socketOrigin + "; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		u, err := url.Parse(a.Origin)
		if err != nil || !strings.EqualFold(r.Host, u.Host) {
			http.Error(w, "Unexpected request host", http.StatusForbidden)
			return
		}
		origin := r.Header.Get("Origin")
		if (origin != "" && origin != a.Origin) || (r.Method != http.MethodGet && r.Method != http.MethodHead && origin != a.Origin) {
			http.Error(w, "Same-origin request required", http.StatusForbidden)
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip, _ := netip.ParseAddr(host)
		uid := "simulator"
		if a.Simulated {
			if !ip.Unmap().IsLoopback() {
				http.Error(w, "Simulator accepts local connections only", http.StatusForbidden)
				return
			}
		} else {
			trusted := false
			for _, prefix := range a.Proxies {
				if prefix.Contains(ip.Unmap()) {
					trusted = true
					break
				}
			}
			values := r.Header.Values("X-Authentik-Uid")
			if !trusted || len(values) != 1 || strings.TrimSpace(values[0]) == "" || strings.Contains(values[0], ",") {
				http.Error(w, "Authenticator identity required", http.StatusUnauthorized)
				return
			}
			uid = values[0]
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, uid)))
	})
}
