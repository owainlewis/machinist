package config

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

var (
	kubeNamePattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	kubeHostPattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	kubeImagePattern    = regexp.MustCompile(`^[a-zA-Z0-9./:_-]+@sha256:[a-f0-9]{64}$`)
	kubeProxyURLPattern = regexp.MustCompile(`^http://[a-z0-9.-]+:3128$`)
)

// Kubernetes is operator-owned execution configuration. Tasks cannot change it.
type Kubernetes struct {
	Context      string   `yaml:"context"`
	Kubeconfig   string   `yaml:"kubeconfig"`
	Namespace    string   `yaml:"namespace"`
	Image        string   `yaml:"image"`
	Secret       string   `yaml:"secret"`
	ProxyURL     string   `yaml:"proxy_url"`
	AllowedHosts []string `yaml:"allowed_hosts"`
	// PrivateNetworks are private address ranges, such as a Gitea server on the
	// LAN, that the egress proxy may reach for a host in AllowedHosts.
	PrivateNetworks []string `yaml:"private_networks"`
}

// validatePrivateNetwork accepts one narrow, private range. A wide range would
// let every job reach a whole network.
func validatePrivateNetwork(network string) error {
	prefix, err := netip.ParsePrefix(network)
	if err != nil {
		return fmt.Errorf("kubernetes.private_networks: entry %q is not an address range such as 10.0.0.5/32", network)
	}
	if prefix != prefix.Masked() {
		return fmt.Errorf("kubernetes.private_networks: entry %q has host bits set; write %s", network, prefix.Masked())
	}
	// Only private ranges (RFC 1918, fc00::/7): public addresses need no entry,
	// and loopback, link-local (cloud metadata) and NAT64 ranges are refused.
	if !prefix.Addr().IsPrivate() || prefix.Addr().Is4In6() {
		return fmt.Errorf("kubernetes.private_networks: entry %q is not a private range (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or fc00::/7)", network)
	}
	if limit := map[bool]int{true: 24, false: 64}[prefix.Addr().Is4()]; prefix.Bits() < limit {
		return fmt.Errorf("kubernetes.private_networks: entry %q is wider than /%d; list the servers' addresses", network, limit)
	}
	return nil
}

func (k Kubernetes) Validate() error {
	if strings.TrimSpace(k.Context) == "" {
		return fmt.Errorf("kubernetes.context: requires an explicit context name (for example, context: my-cluster)")
	}
	if !kubeNamePattern.MatchString(k.Namespace) || len(k.Namespace) > 63 {
		return fmt.Errorf("kubernetes.namespace: %q must be a lowercase DNS label (1-63 characters of a-z, 0-9, or -)", k.Namespace)
	}
	if !kubeNamePattern.MatchString(k.Secret) || len(k.Secret) > 63 {
		return fmt.Errorf("kubernetes.secret: %q must be a lowercase DNS label (1-63 characters of a-z, 0-9, or -)", k.Secret)
	}
	for _, allowed := range k.AllowedHosts {
		if !kubeHostPattern.MatchString(allowed) {
			return fmt.Errorf("kubernetes.allowed_hosts: entry %q is not a valid host name", allowed)
		}
	}
	for _, network := range k.PrivateNetworks {
		if err := validatePrivateNetwork(network); err != nil {
			return err
		}
	}
	if len(k.PrivateNetworks) > 0 && len(k.AllowedHosts) == 0 {
		return fmt.Errorf("kubernetes.private_networks: also list the servers' names in allowed_hosts; the proxy reaches only listed hosts")
	}
	if !kubeImagePattern.MatchString(k.Image) {
		return fmt.Errorf("kubernetes.image: runner image must be pinned by sha256 digest (for example, ghcr.io/owainlewis/machinist-runner@sha256:<64-hex>)")
	}
	if !kubeProxyURLPattern.MatchString(k.ProxyURL) {
		return fmt.Errorf("kubernetes.proxy_url: requires the restricted HTTP CONNECT proxy on port 3128 (for example, http://egress-proxy:3128)")
	}
	return nil
}
