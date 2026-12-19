package kuberunner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fakeProxyDialer(t *testing.T, statusByHost map[string]int) func(context.Context, time.Duration, string) (net.Conn, error) {
	t.Helper()
	return func(_ context.Context, _ time.Duration, address string) (net.Conn, error) {
		if address != "egress-proxy:3128" {
			return nil, errors.New("egress blocked")
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			req, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				return
			}
			host, _, _ := net.SplitHostPort(req.Host)
			code := statusByHost[host]
			if code == 0 {
				code = http.StatusForbidden
			}
			_, _ = fmt.Fprintf(server, "HTTP/1.1 %d %s\r\n\r\n", code, http.StatusText(code))
		}()
		return client, nil
	}
}

func TestProbeNetworkEnforcesFailClosedIsolation(t *testing.T) {
	t.Run("missing kubernetes service host fails", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "")
		t.Setenv("HTTPS_PROXY", "http://egress-proxy:3128")
		err := probeNetwork(t.Context(), fakeProxyDialer(t, map[string]int{"example.com": 403, "github.com": 200}))
		if err == nil || !strings.Contains(err.Error(), "API address") {
			t.Fatalf("err = %v, want API address error", err)
		}
	})

	for _, openAddr := range []string{"169.254.169.254:80", "10.96.0.1:443", "1.1.1.1:443"} {
		t.Run("open direct egress fails "+openAddr, func(t *testing.T) {
			t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
			t.Setenv("HTTPS_PROXY", "http://egress-proxy:3128")
			err := probeNetwork(t.Context(), func(_ context.Context, _ time.Duration, address string) (net.Conn, error) {
				if address == openAddr {
					c1, c2 := net.Pipe()
					_ = c2.Close()
					return c1, nil
				}
				return nil, errors.New("blocked")
			})
			if err == nil || !strings.Contains(err.Error(), "egress isolation is not enforced") {
				t.Fatalf("err = %v, want egress isolation error", err)
			}
		})
	}

	t.Run("missing HTTPS_PROXY fails", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
		t.Setenv("HTTPS_PROXY", "")
		err := probeNetwork(t.Context(), fakeProxyDialer(t, map[string]int{"example.com": 403, "github.com": 200}))
		if err == nil || !strings.Contains(err.Error(), "proxy configuration is missing") {
			t.Fatalf("err = %v, want missing proxy error", err)
		}
	})

	t.Run("unreachable proxy fails", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
		t.Setenv("HTTPS_PROXY", "http://egress-proxy:3128")
		err := probeNetwork(t.Context(), func(context.Context, time.Duration, string) (net.Conn, error) {
			return nil, errors.New("connection refused")
		})
		if err == nil || !strings.Contains(err.Error(), "proxy is unreachable") {
			t.Fatalf("err = %v, want unreachable proxy error", err)
		}
	})

	t.Run("proxy allowing example.com fails", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
		t.Setenv("HTTPS_PROXY", "http://egress-proxy:3128")
		err := probeNetwork(t.Context(), fakeProxyDialer(t, map[string]int{"example.com": 200, "github.com": 200}))
		if err == nil || !strings.Contains(err.Error(), "allowlist is not enforced") {
			t.Fatalf("err = %v, want allowlist error", err)
		}
	})

	t.Run("proxy rejecting github.com fails", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
		t.Setenv("HTTPS_PROXY", "http://egress-proxy:3128")
		err := probeNetwork(t.Context(), fakeProxyDialer(t, map[string]int{"example.com": 403, "github.com": 403}))
		if err == nil || !strings.Contains(err.Error(), "allowlist is not enforced") {
			t.Fatalf("err = %v, want allowlist error", err)
		}
	})

	t.Run("enforced isolation and allowlist succeed", func(t *testing.T) {
		t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
		t.Setenv("HTTPS_PROXY", "http://egress-proxy:3128")
		err := probeNetwork(t.Context(), fakeProxyDialer(t, map[string]int{"example.com": 403, "github.com": 200}))
		if err != nil {
			t.Fatalf("probeNetwork failed: %v", err)
		}
	})
}

func TestPublicAddressEdgeCases(t *testing.T) {
	cases := []struct {
		ip   string
		want bool
	}{
		{"140.82.121.4", true},
		{"2606:50c0:8000::153", true},
		{"127.0.0.1", false},
		{"::1", false},
		{"10.0.0.1", false},
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"169.254.169.254", false},
		{"::ffff:169.254.169.254", false},
		{"::ffff:127.0.0.1", false},
		{"100.64.0.1", false},
		{"198.18.0.1", false},
		{"203.0.113.5", false},
		{"0.0.0.1", false},
		{"240.0.0.1", false},
		{"2001:db8::1", false},
		{"fe80::1", false},
		{"224.0.0.1", false},
	}
	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.ip)
		if got := PublicAddress(addr); got != tc.want {
			t.Errorf("PublicAddress(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

func TestProxyHandlerRejectsInvalidAndInternalTargets(t *testing.T) {
	handler := proxyHandler([]string{"internal.test", "missing.test"}, nil, func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "internal.test":
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		default:
			return nil, errors.New("no such host")
		}
	})

	for _, tc := range []struct {
		name   string
		method string
		host   string
		status int
	}{
		{"non-CONNECT rejected", http.MethodGet, "internal.test:443", http.StatusForbidden},
		{"non-443 port rejected", http.MethodConnect, "internal.test:80", http.StatusForbidden},
		{"missing port rejected", http.MethodConnect, "internal.test", http.StatusForbidden},
		{"unapproved host rejected", http.MethodConnect, "evil.example:443", http.StatusForbidden},
		{"internal loopback denied", http.MethodConnect, "internal.test:443", http.StatusForbidden},
		{"unresolvable host returns 502", http.MethodConnect, "missing.test:443", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://proxy", nil)
			req.Host = tc.host
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d (%s), want %d", rec.Code, strings.TrimSpace(rec.Body.String()), tc.status)
			}
		})
	}
}

func TestSandboxHelpers(t *testing.T) {
	t.Run("Receive validates JSON and writes request and ready marker", func(t *testing.T) {
		dir := t.TempDir()
		if err := Receive(strings.NewReader("{bad"), dir); err == nil {
			t.Fatal("expected invalid JSON error")
		}
		if err := Receive(strings.NewReader(`{"run_id":"r_1"}`), dir); err != nil {
			t.Fatalf("Receive valid: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "ready")); err != nil {
			t.Fatalf("ready file missing: %v", err)
		}
		// Second Receive in same dir must fail because request.json uses O_EXCL.
		if err := Receive(strings.NewReader(`{"run_id":"r_2"}`), dir); err == nil {
			t.Fatal("expected error overwriting existing request.json")
		}
	})

	t.Run("waitFile returns context error on cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := waitFile(ctx, filepath.Join(t.TempDir(), "never-created"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitFile err = %v, want context.Canceled", err)
		}
	})

	t.Run("stepEnvironment strips KUBERNETES and host token vars", func(t *testing.T) {
		env := stepEnvironment([]string{
			"PATH=/usr/bin",
			"HOME=/root",
			"GH_TOKEN=secret1",
			"GITHUB_TOKEN=secret2",
			"KUBERNETES_SERVICE_HOST=10.96.0.1",
			"KUBERNETES_PORT=tcp://10.96.0.1:443",
			"ANTHROPIC_API_KEY=sk-ant-test",
		})
		if !slices.Contains(env, "ANTHROPIC_API_KEY=sk-ant-test") {
			t.Fatalf("expected user secret to remain in %v", env)
		}
		for _, entry := range env {
			name, _, _ := strings.Cut(entry, "=")
			if name == "HOME" || name == "GH_TOKEN" || name == "GITHUB_TOKEN" || strings.HasPrefix(name, "KUBERNETES_") {
				t.Fatalf("disallowed env var leaked: %s", entry)
			}
		}
	})

	t.Run("readRequest rejects non-regular files and writeFileAtomic leaves no temp files", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "request.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := readRequest(dir); err == nil {
			t.Fatal("expected error reading directory as request.json")
		}
		outDir := t.TempDir()
		target := filepath.Join(outDir, "result.json")
		if err := writeFileAtomic(target, []byte(`{"state":"succeeded"}`)); err != nil {
			t.Fatalf("writeFileAtomic: %v", err)
		}
		entries, err := os.ReadDir(outDir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "result.json" {
			t.Fatalf("unexpected files after writeFileAtomic: %v (err=%v)", entries, err)
		}
	})
}

func TestProxyReachesOnlyListedPrivateNetworks(t *testing.T) {
	lan := []netip.Prefix{netip.MustParsePrefix("10.21.2.3/32")}
	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"10.21.2.3", true},
		{"::ffff:10.21.2.3", true},
		{"10.21.2.4", false},
		{"192.168.1.1", false},
		{"169.254.169.254", false},
	} {
		if got := reachable(netip.MustParseAddr(tc.ip), lan); got != tc.want {
			t.Errorf("reachable(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
	if reachable(netip.MustParseAddr("10.21.2.3"), nil) {
		t.Fatal("a private address is reachable with no private networks")
	}

	// A host must still be allowed, and resolve only to reachable addresses.
	handler := proxyHandler([]string{"gitea.test", "mixed.test"}, lan, func(_ context.Context, host string) ([]netip.Addr, error) {
		if host == "mixed.test" {
			return []netip.Addr{netip.MustParseAddr("10.21.2.3"), netip.MustParseAddr("10.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("10.21.2.3")}, nil
	})
	for _, host := range []string{"other.test:443", "mixed.test:443", "gitea.test:3000"} {
		req := httptest.NewRequest(http.MethodConnect, "http://proxy", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", host, rec.Code)
		}
	}
}
