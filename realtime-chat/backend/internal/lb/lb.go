// Package lb implements a round-robin HTTP and WebSocket reverse-proxy load balancer.
package lb

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
)

// ParseTargets parses comma-separated backend base URLs (e.g. "http://127.0.0.1:8081,http://127.0.0.1:8082").
func ParseTargets(raw string) ([]*url.URL, error) {
	parts := strings.Split(raw, ",")
	targets := make([]*url.URL, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		u, err := url.Parse(trimmed)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid backend URL %q", trimmed)
		}
		targets = append(targets, u)
	}
	if len(targets) == 0 {
		return nil, errors.New("at least one backend target URL is required")
	}
	return targets, nil
}

// NewRoundRobinProxy returns an http.Handler that load-balances HTTP requests and
// WebSocket upgrades round-robin across targets.
func NewRoundRobinProxy(targets []*url.URL, logger *slog.Logger) (http.Handler, error) {
	if len(targets) == 0 {
		return nil, errors.New("at least one backend target is required")
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	proxies := make([]*httputil.ReverseProxy, len(targets))
	for i, target := range targets {
		upstream := target
		proxies[i] = &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(upstream)
				pr.Out.Host = pr.In.Host
				pr.SetXForwarded()
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				logger.ErrorContext(r.Context(), "upstream proxy error",
					"upstream", upstream.String(),
					"path", r.URL.Path,
					"err", err,
				)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = fmt.Fprintln(w, `{"error":"upstream server unavailable"}`)
			},
		}
	}

	var counter atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := int((counter.Add(1) - 1) % uint64(len(proxies)))
		w.Header().Set("X-LB-Upstream", targets[idx].Host)
		proxies[idx].ServeHTTP(w, r)
	}), nil
}
