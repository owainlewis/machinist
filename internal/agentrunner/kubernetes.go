package agentrunner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"strings"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/kuberunner"
	"github.com/owainlewis/machinist/internal/runner"
)

// Kubernetes runs each agent in its own gVisor Job. Credentials live in one
// Secret that only the Job reads, so this process never holds them.
type Kubernetes struct {
	connector     kuberunner.Connector
	dataDirectory string
}

func NewKubernetes(runnerConfig config.Runner) (*Kubernetes, error) {
	if runnerConfig.Kubernetes == nil {
		return nil, errors.New("this runner has no [kubernetes] configuration")
	}
	if err := runnerConfig.Kubernetes.Validate(); err != nil {
		return nil, err
	}
	return &Kubernetes{connector: kuberunner.Connector{Config: *runnerConfig.Kubernetes}, dataDirectory: runnerConfig.DataDirectory}, nil
}

func (k *Kubernetes) Execute(ctx context.Context, request runner.RunRequest) runner.RunResult {
	return k.connector.Execute(ctx, request, k.dataDirectory)
}

// forDaemon gives the daemon a stable scope across Pod replacements, even
// with ephemeral storage. Each runner must use its own runner token. A
// standalone runner check remains outside the daemon's sweep.
func (k Kubernetes) forDaemon(controlPlane, token string) *Kubernetes {
	controlPlane = strings.TrimRight(controlPlane, "/")
	data := filepath.Clean(k.dataDirectory)
	id := sha256.Sum256([]byte("machinist/kubernetes/runner\x00" + controlPlane + "\x00" + data + "\x00" + token))
	k.connector.RunnerID = hex.EncodeToString(id[:12])
	return &k
}

func (k *Kubernetes) SweepOrphans(ctx context.Context, log io.Writer) ([]string, error) {
	return k.connector.SweepOrphans(ctx, log)
}
