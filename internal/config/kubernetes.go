package config

import (
	"fmt"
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
	if !kubeImagePattern.MatchString(k.Image) {
		return fmt.Errorf("kubernetes.image: runner image must be pinned by sha256 digest (for example, ghcr.io/owainlewis/machinist-runner@sha256:<64-hex>)")
	}
	if !kubeProxyURLPattern.MatchString(k.ProxyURL) {
		return fmt.Errorf("kubernetes.proxy_url: requires the restricted HTTP CONNECT proxy on port 3128 (for example, http://egress-proxy:3128)")
	}
	return nil
}
