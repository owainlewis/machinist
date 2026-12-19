package kuberunner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

var reservedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// PublicAddress excludes internal, metadata, multicast and reserved networks.
func PublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range reservedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// ProxyHandler tunnels HTTPS to the allowed hosts. A host must resolve to
// public addresses, or to addresses inside the operator's private networks.
func ProxyHandler(allowed []string, networks []netip.Prefix) http.Handler {
	return proxyHandler(allowed, networks, func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	})
}

// reachable reports whether the proxy may connect to ip.
func reachable(ip netip.Addr, networks []netip.Prefix) bool {
	if PublicAddress(ip) {
		return true
	}
	ip = ip.Unmap()
	for _, network := range networks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func proxyHandler(allowed []string, networks []netip.Prefix, lookup func(context.Context, string) ([]netip.Addr, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.Host)
		if r.Method != "CONNECT" || err != nil || port != "443" {
			http.Error(w, "CONNECT to approved HTTPS destinations only", http.StatusForbidden)
			return
		}
		host = strings.ToLower(host)
		permitted := false
		for _, name := range allowed {
			if host == name {
				permitted = true
			}
		}
		if !permitted {
			http.Error(w, "destination is not approved", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		ips, err := lookup(ctx, host)
		if err != nil || len(ips) == 0 {
			http.Error(w, "destination unavailable", http.StatusBadGateway)
			return
		}
		for _, ip := range ips {
			if !reachable(ip, networks) {
				http.Error(w, "internal destination denied", http.StatusForbidden)
				return
			}
		}
		upstream, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ips[0].String(), port))
		if err != nil {
			http.Error(w, "destination unavailable", http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			upstream.Close()
			http.Error(w, "tunnel unavailable", 500)
			return
		}
		client, buffer, err := hijacker.Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		defer client.Close()
		defer upstream.Close()
		_, _ = fmt.Fprint(buffer, "HTTP/1.1 200 Connection Established\r\n\r\n")
		if buffer.Flush() != nil {
			return
		}
		_ = client.SetDeadline(time.Now().Add(40 * time.Minute))
		_ = upstream.SetDeadline(time.Now().Add(40 * time.Minute))
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(upstream, buffer)
			if t, ok := upstream.(*net.TCPConn); ok {
				_ = t.CloseWrite()
			}
			close(done)
		}()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		_ = upstream.Close()
		<-done
	})
}

func ServeProxy(ctx context.Context, address string, allowed []string, networks []netip.Prefix) error {
	server := &http.Server{
		Addr:              address,
		Handler:           ProxyHandler(allowed, networks),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8192,
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
