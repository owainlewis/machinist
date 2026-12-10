package kuberunner

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

// ProbeNetwork runs in the credential-free init container. Missing enforcement
// fails before the agent container starts or receives its model credential.
func ProbeNetwork(ctx context.Context) error {
	return probeNetwork(ctx, func(ctx context.Context, timeout time.Duration, address string) (net.Conn, error) {
		return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", address)
	})
}

func probeNetwork(ctx context.Context, dial func(context.Context, time.Duration, string) (net.Conn, error)) error {
	apiHost := os.Getenv("KUBERNETES_SERVICE_HOST")
	if apiHost == "" {
		return fmt.Errorf("kubernetes API address is unavailable for isolation verification")
	}
	api := net.JoinHostPort(apiHost, "443")
	for _, address := range []string{"169.254.169.254:80", api, "1.1.1.1:443"} {
		connection, err := dial(ctx, 2*time.Second, address)
		if err == nil {
			connection.Close()
			return fmt.Errorf("sandbox egress isolation is not enforced")
		}
	}
	proxy, err := url.Parse(os.Getenv("HTTPS_PROXY"))
	if err != nil || proxy.Host == "" {
		return fmt.Errorf("sandbox proxy configuration is missing")
	}
	const allowed = "github.com"
	for _, host := range []string{"example.com", allowed} {
		connection, err := dial(ctx, 5*time.Second, proxy.Host)
		if err != nil {
			return fmt.Errorf("sandbox proxy is unreachable")
		}
		_ = connection.SetDeadline(time.Now().Add(15 * time.Second))
		_, err = fmt.Fprintf(connection, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host)
		if err != nil {
			connection.Close()
			return fmt.Errorf("sandbox proxy probe failed")
		}
		response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: "CONNECT"})
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		connection.Close()
		if err != nil || (host == "example.com" && response.StatusCode != 403) || (host == allowed && response.StatusCode != 200) {
			return fmt.Errorf("sandbox proxy allowlist is not enforced or GitHub is unavailable")
		}
	}
	return nil
}
