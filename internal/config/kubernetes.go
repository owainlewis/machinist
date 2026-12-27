package config

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	defaultKubernetesRuntimeClass       = "gvisor"
	defaultKubernetesWorkspaceSizeLimit = "2Gi"
)

var (
	kubeNamePattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	kubeHostPattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	kubeImagePattern    = regexp.MustCompile(`^[a-zA-Z0-9./:_-]+@sha256:[a-f0-9]{64}$`)
	kubeProxyURLPattern = regexp.MustCompile(`^http://[a-z0-9.-]+:3128$`)
	kubeQuantityPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?|\.[0-9]+)(m|Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$`)
)

// Kubernetes is operator-owned execution configuration. Tasks cannot change it.
type Kubernetes struct {
	Context            string               `yaml:"context"`
	Kubeconfig         string               `yaml:"kubeconfig"`
	Namespace          string               `yaml:"namespace"`
	Image              string               `yaml:"image"`
	Secret             string               `yaml:"secret"`
	ProxyURL           string               `yaml:"proxy_url"`
	AllowedHosts       []string             `yaml:"allowed_hosts"`
	RuntimeClassName   *string              `yaml:"runtime_class_name"`
	Resources          *KubernetesResources `yaml:"resources"`
	WorkspaceSizeLimit string               `yaml:"workspace_size_limit"`
}

// KubernetesResources configures CPU, memory, and ephemeral-storage requests
// and limits for each sandbox Job container.
type KubernetesResources struct {
	Requests KubernetesResourceList `yaml:"requests"`
	Limits   KubernetesResourceList `yaml:"limits"`
}

// KubernetesResourceList holds Kubernetes quantity strings for one resource
// tier (requests or limits). Empty fields fall back to the defaults.
type KubernetesResourceList struct {
	CPU              string `yaml:"cpu"`
	Memory           string `yaml:"memory"`
	EphemeralStorage string `yaml:"ephemeral_storage"`
}

// EffectiveRuntimeClassName returns the configured RuntimeClass name,
// defaulting to "gvisor" when omitted. An explicit empty string selects the
// cluster's default runtime (such as runc).
func (k Kubernetes) EffectiveRuntimeClassName() string {
	if k.RuntimeClassName == nil {
		return defaultKubernetesRuntimeClass
	}
	return strings.TrimSpace(*k.RuntimeClassName)
}

// EffectiveRequests returns the container resource requests for a sandbox Job.
func (k Kubernetes) EffectiveRequests() map[string]string {
	out := map[string]string{"cpu": "1", "memory": "4Gi", "ephemeral-storage": "8Gi"}
	if k.Resources != nil {
		applyResourceList(out, k.Resources.Requests)
	}
	return out
}

// EffectiveLimits returns the container resource limits for a sandbox Job.
func (k Kubernetes) EffectiveLimits() map[string]string {
	out := map[string]string{"cpu": "2", "memory": "4Gi", "ephemeral-storage": "8Gi"}
	if k.Resources != nil {
		applyResourceList(out, k.Resources.Limits)
	}
	return out
}

// EffectiveWorkspaceSizeLimit returns the sizeLimit for the Job source emptyDir.
func (k Kubernetes) EffectiveWorkspaceSizeLimit() string {
	if size := strings.TrimSpace(k.WorkspaceSizeLimit); size != "" {
		return size
	}
	return defaultKubernetesWorkspaceSizeLimit
}

func applyResourceList(dst map[string]string, src KubernetesResourceList) {
	if v := strings.TrimSpace(src.CPU); v != "" {
		dst["cpu"] = v
	}
	if v := strings.TrimSpace(src.Memory); v != "" {
		dst["memory"] = v
	}
	if v := strings.TrimSpace(src.EphemeralStorage); v != "" {
		dst["ephemeral-storage"] = v
	}
}

var kubeQuantityScale = map[string]float64{
	"":   1,
	"m":  1e-3,
	"k":  1e3,
	"M":  1e6,
	"G":  1e9,
	"T":  1e12,
	"P":  1e15,
	"E":  1e18,
	"Ki": 1024,
	"Mi": 1024 * 1024,
	"Gi": 1024 * 1024 * 1024,
	"Ti": 1024 * 1024 * 1024 * 1024,
	"Pi": 1024 * 1024 * 1024 * 1024 * 1024,
	"Ei": 1024 * 1024 * 1024 * 1024 * 1024 * 1024,
}

func parseKubeQuantity(raw string) (float64, bool) {
	match := kubeQuantityPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if match == nil {
		return 0, false
	}
	value, err := strconv.ParseFloat(match[1], 64)
	if err != nil || value <= 0 {
		return 0, false
	}
	return value * kubeQuantityScale[match[2]], true
}

func validKubeQuantity(raw string) bool {
	_, ok := parseKubeQuantity(raw)
	return ok
}

func validateResourceList(prefix string, list KubernetesResourceList) error {
	for _, field := range []struct{ name, value string }{
		{"cpu", list.CPU},
		{"memory", list.Memory},
		{"ephemeral_storage", list.EphemeralStorage},
	} {
		if strings.TrimSpace(field.value) != "" && !validKubeQuantity(field.value) {
			return fmt.Errorf("%s.%s: %q must be a positive Kubernetes quantity (for example, 500m, 1Gi, or 10Gi)", prefix, field.name, field.value)
		}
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
	if k.RuntimeClassName != nil && *k.RuntimeClassName != "" {
		if rc := strings.TrimSpace(*k.RuntimeClassName); rc == "" || !kubeHostPattern.MatchString(rc) || len(rc) > 253 {
			return fmt.Errorf("kubernetes.runtime_class_name: %q must be a valid DNS subdomain (for example, gvisor) or explicit empty string \"\" for the cluster default runtime", *k.RuntimeClassName)
		}
	}
	if strings.TrimSpace(k.WorkspaceSizeLimit) != "" && !validKubeQuantity(k.WorkspaceSizeLimit) {
		return fmt.Errorf("kubernetes.workspace_size_limit: %q must be a positive Kubernetes quantity (for example, 2Gi or 10Gi)", k.WorkspaceSizeLimit)
	}
	if k.Resources != nil {
		if err := validateResourceList("kubernetes.resources.requests", k.Resources.Requests); err != nil {
			return err
		}
		if err := validateResourceList("kubernetes.resources.limits", k.Resources.Limits); err != nil {
			return err
		}
		requests := k.EffectiveRequests()
		limits := k.EffectiveLimits()
		for _, field := range []struct{ key, yamlName string }{
			{"cpu", "cpu"},
			{"memory", "memory"},
			{"ephemeral-storage", "ephemeral_storage"},
		} {
			reqVal, reqOK := parseKubeQuantity(requests[field.key])
			limVal, limOK := parseKubeQuantity(limits[field.key])
			if reqOK && limOK && reqVal > limVal {
				return fmt.Errorf("kubernetes.resources.requests.%s (%s) exceeds limit (%s); lower the request or raise the limit", field.yamlName, requests[field.key], limits[field.key])
			}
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
