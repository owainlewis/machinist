package agentrunner

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/config"
)

func TestNewKubernetesValidatesAndNeedsNoLocalCredentials(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	if _, err := NewKubernetes(config.Runner{}); err == nil || !strings.Contains(err.Error(), "kubernetes") {
		t.Fatalf("error = %v", err)
	}
	if _, err := NewKubernetes(config.Runner{Kubernetes: &config.Kubernetes{}}); err == nil {
		t.Fatal("invalid configuration accepted")
	}
	valid := config.Kubernetes{Context: "c", Namespace: "n", Image: "example.test/runner@sha256:" + strings.Repeat("a", 64), Secret: "s", ProxyURL: "http://egress:3128"}
	if _, err := NewKubernetes(config.Runner{Kubernetes: &valid}); err != nil {
		t.Fatal(err)
	}
	valid.AllowedHosts = []string{"bad host,evil.test"}
	if _, err := NewKubernetes(config.Runner{Kubernetes: &valid}); err == nil || !strings.Contains(err.Error(), "allowed_hosts") {
		t.Fatalf("error = %v", err)
	}
}

func TestKubernetesDaemonReportsSweptJob(t *testing.T) {
	plane := newFakeControlPlane()
	server := httptest.NewServer(plane)
	defer server.Close()
	dir := t.TempDir()
	cfg := config.Runner{ControlPlane: server.URL, TokenFile: filepath.Join(dir, "token"), DataDirectory: dir,
		Kubernetes: &config.Kubernetes{Context: "test", Namespace: "shared", Image: "example.test/runner@sha256:" + strings.Repeat("a", 64), Secret: "agent", ProxyURL: "http://egress:3128"}}
	k, err := NewKubernetes(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.TokenFile, []byte("runner-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := NewDaemon(cfg, k, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewDaemon(cfg, (*Kubernetes)(nil), io.Discard); err != nil {
		t.Fatal(err)
	}
	owner := k.forDaemon(server.URL, "runner-token").connector.RunnerID
	alias := *k
	alias.dataDirectory += "/./"
	if alias.forDaemon(server.URL+"//", "runner-token").connector.RunnerID != owner {
		t.Fatal("equivalent runner configuration changed the sweep scope")
	}
	if owner == "" || owner == k.forDaemon(server.URL, "sibling-token").connector.RunnerID || k.connector.RunnerID != "" {
		t.Fatal("daemon scope missing or shared with sibling or runner check")
	}
	sum := sha256.Sum256([]byte(fixtureRun))
	name := fmt.Sprintf("run-%x", sum[:12])
	script := fmt.Sprintf(`#!/bin/sh
test "$1 $2 $3 $4" = "--context test --namespace shared" || exit 1
shift 5
case "$*" in
"get jobs -l app.kubernetes.io/managed-by=machinist,machinist.dev/runner-id=%[1]s -o json")
	echo '{"items":[{"metadata":{"name":"%[2]s","labels":{"app.kubernetes.io/managed-by":"machinist","machinist.dev/runner-id":"%[1]s","machinist.dev/run-id":"%[3]s"}}}]}'
	;;
"delete job %[2]s "*) touch "$REMOVED" ;;
"get pods -l job-name=%[2]s -o json") test -f "$REMOVED" && echo '{"items":[]}' ;;
*) exit 1 ;;
esac
`, owner, name, fixtureRun)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REMOVED", filepath.Join(dir, "removed"))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Zero slots let startup recovery finish without polling for new work.
	if err := d.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := plane.completion(fixtureRun); got.State != "cancelled" {
		t.Fatalf("completion = %+v", got)
	}
}
