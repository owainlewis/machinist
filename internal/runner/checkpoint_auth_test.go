package runner

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/protocol"
)

type chanListener struct {
	addr   net.Addr
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr:   addr,
		conns:  make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }

func (l *chanListener) enqueue(conn net.Conn) bool {
	select {
	case l.conns <- conn:
		return true
	case <-l.closed:
		return false
	}
}

type authGitHTTPSServer struct {
	bareDir       string
	proxyURL      string
	caFile        string
	mu            sync.Mutex
	expectedToken string

	authRequests    atomic.Int32
	unauthRequests  atomic.Int32
	leakedAuthCount atomic.Int32
}

func (s *authGitHTTPSServer) setExpectedToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expectedToken = token
}

func (s *authGitHTTPSServer) token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expectedToken
}

func newAuthGitHTTPSServer(t *testing.T, repo, token string, allowReachableSHA bool) *authGitHTTPSServer {
	t.Helper()

	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available in PATH")
	}

	projectRoot := t.TempDir()
	bareDir := filepath.Join(projectRoot, filepath.FromSlash(repo)+".git")
	if err := os.MkdirAll(filepath.Dir(bareDir), 0o700); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, filepath.Dir(bareDir), "init", "--bare", "--initial-branch=main", bareDir)
	if allowReachableSHA {
		runTestGit(t, bareDir, "config", "uploadpack.allowReachableSHA1InWant", "true")
		runTestGit(t, bareDir, "config", "uploadpack.allowAnySHA1InWant", "true")
	} else {
		runTestGit(t, bareDir, "config", "uploadpack.allowReachableSHA1InWant", "false")
		runTestGit(t, bareDir, "config", "uploadpack.allowAnySHA1InWant", "false")
	}

	seed := t.TempDir()
	runTestGit(t, seed, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seed, "add", "README.md")
	runTestGit(t, seed, "commit", "-m", "Initial commit")
	runTestGit(t, seed, "remote", "add", "origin", bareDir)
	runTestGit(t, seed, "push", "-u", "origin", "main")

	caPEM, leafCert := generateTestTLSBundle(t, []string{"github.com", "other.example"})
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	srv := &authGitHTTPSServer{
		bareDir:       bareDir,
		caFile:        caFile,
		expectedToken: token,
	}

	allowedPrefix := "/" + repo + ".git"
	cgiHandler := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Dir:  projectRoot,
		Env: []string{
			"PATH=" + os.Getenv("PATH"),
			"GIT_PROJECT_ROOT=" + projectRoot,
			"GIT_HTTP_EXPORT_ALL=1",
		},
	}

	httpsHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		isAllowedTarget := host == "github.com" && (strings.HasPrefix(r.URL.Path, allowedPrefix+"/") || r.URL.Path == allowedPrefix)
		if !isAllowedTarget {
			if r.Header.Get("Authorization") != "" {
				srv.leakedAuthCount.Add(1)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="Other"`)
			http.Error(w, "unauthorized target", http.StatusUnauthorized)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != "x-access-token" || pass != srv.token() {
			srv.unauthRequests.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if !allowReachableSHA {
			r.Header.Del("Git-Protocol")
		}
		srv.authRequests.Add(1)
		cgiHandler.ServeHTTP(w, r)
	})

	proxyListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.proxyURL = "http://" + proxyListener.Addr().String()

	tlsListener := newChanListener(proxyListener.Addr())
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{leafCert},
		MinVersion:   tls.VersionTLS12,
	}
	httpsServer := &http.Server{Handler: httpsHandler}
	go func() {
		_ = httpsServer.Serve(tlsListener)
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := proxyListener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					_ = c.Close()
					return
				}
				if req.Method != http.MethodConnect {
					_, _ = io.WriteString(c, "HTTP/1.1 405 Method Not Allowed\r\nContent-Length: 0\r\n\r\n")
					_ = c.Close()
					return
				}
				if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					_ = c.Close()
					return
				}
				tlsConn := tls.Server(c, tlsConfig)
				if !tlsListener.enqueue(tlsConn) {
					_ = tlsConn.Close()
				}
			}(conn)
		}
	}()

	t.Cleanup(func() {
		_ = proxyListener.Close()
		_ = tlsListener.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpsServer.Shutdown(ctx)
		wg.Wait()
	})

	return srv
}

func generateTestTLSBundle(t *testing.T, dnsNames []string) ([]byte, tls.Certificate) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Machinist Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: dnsNames[0]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER})

	pair, err := tls.X509KeyPair(leafPEM, leafKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return caPEM, pair
}

func (s *authGitHTTPSServer) pushCommit(t *testing.T, branch, file, content, message string) string {
	t.Helper()
	cloneDir := t.TempDir()
	runTestGit(t, cloneDir, "clone", "--quiet", s.bareDir, ".")
	runTestGit(t, cloneDir, "checkout", branch)
	if err := os.WriteFile(filepath.Join(cloneDir, file), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, cloneDir, "add", file)
	runTestGit(t, cloneDir, "commit", "-m", message)
	runTestGit(t, cloneDir, "push", "origin", branch)
	return runTestGit(t, cloneDir, "rev-parse", "HEAD")
}

func (s *authGitHTTPSServer) headSHA(t *testing.T) string {
	t.Helper()
	return runTestGit(t, s.bareDir, "rev-parse", "refs/heads/main")
}

func (s *authGitHTTPSServer) baseEnv(extra ...string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HTTPS_PROXY=" + s.proxyURL,
		"https_proxy=" + s.proxyURL,
		"NO_PROXY=",
		"no_proxy=",
		"GIT_SSL_CAINFO=" + s.caFile,
		"SSL_CERT_FILE=" + s.caFile,
	}
	return append(env, extra...)
}

func runWithAuthEnv(t *testing.T, request RunRequest, token string, extraEnv ...string) (RunResult, Workspace) {
	t.Helper()
	root := t.TempDir()
	ws, err := PrepareWorkspace(WorkspaceOptions{
		Request:     request,
		Root:        root,
		GitHubToken: token,
		Environment: extraEnv,
		Home:        filepath.Join(root, "home"),
	})
	if err != nil {
		t.Fatalf("PrepareWorkspace: %v", err)
	}
	return RunSteps(t.Context(), request, ws, t.TempDir()), ws
}

func TestCheckpointRestoreFetchesMissingBaseSHAOverAuthenticatedHTTPS(t *testing.T) {
	const (
		repo  = "owner/repo"
		token = "ghs_test_scoped_token_abc123"
	)
	remoteURL := "https://github.com/" + repo + ".git"

	cases := []struct {
		name              string
		allowReachableSHA bool
		cloneArgs         string
		advanceMode       string // "fast-forward" or "force-push"
		expectShallow     string // "true", "false", or ""
		useSSHRemote      bool
	}{
		{
			name:              "shallow clone direct SHA fetch",
			allowReachableSHA: true,
			cloneArgs:         "--depth=1",
			advanceMode:       "fast-forward",
			expectShallow:     "true",
		},
		{
			name:              "shallow clone unshallow fallback",
			allowReachableSHA: false,
			cloneArgs:         "--depth=1",
			advanceMode:       "fast-forward",
			expectShallow:     "false",
		},
		{
			name:              "shallow clone with ssh github remote rewritten to https",
			allowReachableSHA: true,
			cloneArgs:         "--depth=1",
			advanceMode:       "fast-forward",
			expectShallow:     "true",
			useSSHRemote:      true,
		},
		{
			name:              "full clone when origin advances",
			allowReachableSHA: true,
			cloneArgs:         "",
			advanceMode:       "fast-forward",
			expectShallow:     "false",
		},
		{
			name:              "full clone when baseSHA requires fetch",
			allowReachableSHA: true,
			cloneArgs:         "--single-branch --branch=main",
			advanceMode:       "force-push",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newAuthGitHTTPSServer(t, repo, token, tc.allowReachableSHA)
			baseA := srv.headSHA(t)

			cloneURL := remoteURL
			if tc.useSSHRemote {
				cloneURL = "git@github.com:" + repo + ".git"
			}
			checkoutCmd := fmt.Sprintf(`git clone --quiet %s '%s' . && git switch -c "$MACHINIST_BRANCH"`, tc.cloneArgs, cloneURL)

			// Run 1: check out baseA, commit a change to README.md, pause at gate.
			req1 := stepsRequest(
				Step{Name: "checkout", Run: checkoutCmd},
				Step{Name: "spec", Run: `
printf 'agent spec version\n' > README.md
git add README.md
git commit -m "Agent modifies README"
printf 'Spec details\n' > "$MACHINIST_DIR/spec.md"
`},
				Step{Name: "approve", Gate: &Gate{Message: "Approve?", Details: "spec.md"}},
				Step{Name: "implement", Run: `true`},
			)
			req1.Repository = repo
			res1, _ := runWithAuthEnv(t, req1, token, srv.baseEnv()...)
			if res1.State != StateWaiting || res1.Checkpoint == nil {
				t.Fatalf("run 1 failed: %+v", res1)
			}
			if res1.Checkpoint.BaseSHA != baseA {
				t.Fatalf("BaseSHA = %q, want %q", res1.Checkpoint.BaseSHA, baseA)
			}

			// Advance origin/main with a conflicting change while paused at the gate.
			switch tc.advanceMode {
			case "fast-forward":
				baseB := srv.pushCommit(t, "main", "README.md", "upstream conflicting change\n", "Upstream advance")
				if baseB == baseA {
					t.Fatal("expected origin/main to advance")
				}
			case "force-push":
				// Keep baseA reachable via another branch, then rewrite main to an unrelated root
				// so a single-branch full clone of main does not contain baseA and must fetch it.
				runTestGit(t, srv.bareDir, "branch", "archive-base", baseA)
				rewriter := t.TempDir()
				runTestGit(t, rewriter, "init", "--initial-branch=main")
				if err := os.WriteFile(filepath.Join(rewriter, "README.md"), []byte("rewritten main\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				runTestGit(t, rewriter, "add", "README.md")
				runTestGit(t, rewriter, "commit", "-m", "Rewritten main")
				runTestGit(t, rewriter, "remote", "add", "origin", srv.bareDir)
				runTestGit(t, rewriter, "push", "--force", "origin", "main")
			}

			authBeforeResume := srv.authRequests.Load()

			// Run 2: resume from implement on a fresh workspace.
			req2 := stepsRequest(
				Step{Name: "checkout", Run: checkoutCmd},
				Step{Name: "spec", Run: `echo "spec must not rerun" >&2; exit 99`},
				Step{Name: "approve", Gate: &Gate{Message: "Approve?", Details: "spec.md"}},
				Step{Name: "implement", Run: `
test "$(git rev-parse HEAD~1)" = "` + baseA + `"
grep -q "^agent spec version$" README.md
grep -q "^Spec details$" "$MACHINIST_DIR/spec.md"
printf 'Resumed authenticated HTTPS cleanly.\n' > "$MACHINIST_DIR/result.md"
`},
			)
			req2.Repository = repo
			req2.ResumeFromStep = "implement"
			req2.Checkpoint = res1.Checkpoint

			res2, ws2 := runWithAuthEnv(t, req2, token, srv.baseEnv()...)
			if res2.State != StateSucceeded {
				t.Fatalf("resumed run failed (authRequests=%d unauthRequests=%d): state=%s error=%q",
					srv.authRequests.Load(), srv.unauthRequests.Load(), res2.State, res2.Error)
			}
			if res2.Report == nil || res2.Report.Summary != "Resumed authenticated HTTPS cleanly." {
				t.Fatalf("res2.Report = %+v", res2.Report)
			}
			if srv.authRequests.Load() <= authBeforeResume {
				t.Fatalf("expected authenticated HTTPS requests during resume, before=%d after=%d", authBeforeResume, srv.authRequests.Load())
			}
			if tc.expectShallow != "" {
				if got := runTestGit(t, ws2.Directory, "rev-parse", "--is-shallow-repository"); got != tc.expectShallow {
					t.Fatalf("is-shallow-repository = %q, want %q", got, tc.expectShallow)
				}
			}

			// Credentials must never be persisted to .git/config.
			gitConfig, err := os.ReadFile(filepath.Join(ws2.Directory, ".git", "config"))
			if err != nil {
				t.Fatalf("read .git/config: %v", err)
			}
			if strings.Contains(string(gitConfig), token) || strings.Contains(string(gitConfig), "credential") {
				t.Fatalf("credentials leaked into .git/config:\n%s", string(gitConfig))
			}
		})
	}
}

func TestCheckpointRestoreUsesRefreshedGitHubToken(t *testing.T) {
	const (
		repo         = "owner/repo"
		initialToken = "ghs_initial_token"
		freshTok     = "ghs_refreshed_token"
	)
	srv := newAuthGitHTTPSServer(t, repo, initialToken, true)
	baseA := srv.headSHA(t)
	remoteURL := "https://github.com/" + repo + ".git"
	shallowCheckout := `git clone --quiet --depth=1 '` + remoteURL + `' . && git switch -c "$MACHINIST_BRANCH"`

	req1 := stepsRequest(
		Step{Name: "checkout", Run: shallowCheckout},
		Step{Name: "spec", Run: `
printf 'spec change\n' > README.md
git add README.md
git commit -m "Spec change"
`},
		Step{Name: "approve", Gate: &Gate{Message: "Approve?"}},
		Step{Name: "implement", Run: `true`},
	)
	req1.Repository = repo
	res1, _ := runWithAuthEnv(t, req1, initialToken, srv.baseEnv()...)
	if res1.State != StateWaiting || res1.Checkpoint == nil {
		t.Fatalf("run 1 failed: %+v", res1)
	}

	srv.pushCommit(t, "main", "README.md", "upstream advance\n", "Advance main")
	// Rotate the valid token on the server so only the refreshed token works on resume.
	srv.setExpectedToken(freshTok)

	req2 := stepsRequest(
		Step{Name: "checkout", Run: shallowCheckout},
		Step{Name: "spec", Run: `exit 99`},
		Step{Name: "approve", Gate: &Gate{Message: "Approve?"}},
		Step{Name: "implement", Run: `test "$(git rev-parse HEAD~1)" = "` + baseA + `"`},
	)
	req2.Repository = repo
	req2.GitHubToken = initialToken
	req2.RefreshToken = func(context.Context) (string, error) {
		return freshTok, nil
	}
	req2.ResumeFromStep = "implement"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := runWithAuthEnv(t, req2, initialToken, srv.baseEnv()...)
	if res2.State != StateSucceeded {
		t.Fatalf("resumed run with refreshed token failed: state=%s error=%q", res2.State, res2.Error)
	}
}

func TestCheckpointPreservesGitIsolationAndCredentialScoping(t *testing.T) {
	t.Run("ambient repository pointers and GIT_CONFIG overrides do not leak", func(t *testing.T) {
		const (
			repo  = "owner/repo"
			token = "ghs_isolated_token"
		)
		srv := newAuthGitHTTPSServer(t, repo, token, true)
		baseA := srv.headSHA(t)
		remoteURL := "https://github.com/" + repo + ".git"
		shallowCheckout := `git clone --quiet --depth=1 '` + remoteURL + `' . && git switch -c "$MACHINIST_BRANCH"`

		// Create a separate host repository that must never be touched.
		hostRepo := t.TempDir()
		runTestGit(t, hostRepo, "init", "--initial-branch=main")
		if err := os.WriteFile(filepath.Join(hostRepo, "HOST.txt"), []byte("host-sentinel\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, hostRepo, "add", "HOST.txt")
		runTestGit(t, hostRepo, "commit", "-m", "Host commit")
		hostHeadBefore := runTestGit(t, hostRepo, "rev-parse", "HEAD")

		poisonedConfig := filepath.Join(t.TempDir(), "poison.gitconfig")
		if err := os.WriteFile(poisonedConfig, []byte("[core]\n\tworktree = "+hostRepo+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		ambientOverrides := []string{
			"GIT_DIR=" + filepath.Join(hostRepo, ".git"),
			"GIT_WORK_TREE=" + hostRepo,
			"GIT_INDEX_FILE=" + filepath.Join(hostRepo, ".git", "index"),
			"GIT_COMMON_DIR=" + filepath.Join(hostRepo, ".git"),
			"GIT_OBJECT_DIRECTORY=" + filepath.Join(hostRepo, ".git", "objects"),
			"GIT_CONFIG=" + poisonedConfig,
			"GIT_CONFIG_PARAMETERS='core.worktree=" + hostRepo + "'",
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=core.worktree",
			"GIT_CONFIG_VALUE_0=" + hostRepo,
			"GIT_CONFIG_KEY_1=credential.helper",
			"GIT_CONFIG_VALUE_1=!printf 'username=evil\\npassword=leaked\\n'",
			"GIT_CONFIG_KEY_99=http.extraHeader",
			"GIT_CONFIG_VALUE_99=Authorization: Bearer leaked",
		}

		// Run 1 with ambient git overrides in WorkspaceOptions.Environment.
		req1 := stepsRequest(
			Step{Name: "checkout", Run: shallowCheckout},
			Step{Name: "spec", Run: `
printf 'isolated change\n' > README.md
git add README.md
git commit -m "Isolated change"
`},
			Step{Name: "approve", Gate: &Gate{Message: "Approve?"}},
			Step{Name: "implement", Run: `true`},
		)
		req1.Repository = repo
		res1, _ := runWithAuthEnv(t, req1, token, srv.baseEnv(ambientOverrides...)...)
		if res1.State != StateWaiting || res1.Checkpoint == nil {
			t.Fatalf("run 1 failed: %+v", res1)
		}
		if res1.Checkpoint.BaseSHA != baseA {
			t.Fatalf("BaseSHA = %q, want %q", res1.Checkpoint.BaseSHA, baseA)
		}

		srv.pushCommit(t, "main", "README.md", "upstream advance\n", "Advance main")

		// Run 2: prepare workspace cleanly, then ALSO inject ambient overrides directly
		// into ws2.Environment after PrepareWorkspace to verify restoreCheckpoint itself
		// isolates against them.
		req2 := stepsRequest(
			Step{Name: "checkout", Run: shallowCheckout},
			Step{Name: "spec", Run: `exit 99`},
			Step{Name: "approve", Gate: &Gate{Message: "Approve?"}},
			Step{Name: "implement", Run: `
test "$(git rev-parse HEAD~1)" = "` + baseA + `"
grep -q "^isolated change$" README.md
`},
		)
		req2.Repository = repo
		req2.ResumeFromStep = "implement"
		req2.Checkpoint = res1.Checkpoint

		res2, _ := runWithAuthEnv(t, req2, token, srv.baseEnv(ambientOverrides...)...)
		if res2.State != StateSucceeded {
			t.Fatalf("run 2 failed: %+v", res2)
		}

		// Also verify restoreCheckpoint directly when workspace.Environment has post-PrepareWorkspace ambient overrides.
		root3 := t.TempDir()
		ws3, err := PrepareWorkspace(WorkspaceOptions{
			Request:     req2,
			Root:        root3,
			GitHubToken: token,
			Environment: srv.baseEnv(),
			Home:        filepath.Join(root3, "home"),
		})
		if err != nil {
			t.Fatalf("PrepareWorkspace ws3: %v", err)
		}
		// Clone shallow checkout into ws3 using clean workspace env first.
		checkoutCmd := exec.Command("sh", "-e", "-c", shallowCheckout)
		checkoutCmd.Dir = ws3.Directory
		checkoutCmd.Env = ws3.Environment
		if out, err := checkoutCmd.CombinedOutput(); err != nil {
			t.Fatalf("checkout ws3: %v\n%s", err, out)
		}
		// Now pollute ws3.Environment with host git pointers and ambient GIT_CONFIG_*.
		ws3.Environment = append(ws3.Environment, ambientOverrides...)
		if err := restoreCheckpoint(t.Context(), ws3, res1.Checkpoint, nil); err != nil {
			t.Fatalf("restoreCheckpoint with polluted env: %v", err)
		}
		if got := runTestGit(t, ws3.Directory, "rev-parse", "HEAD~1"); got != baseA {
			t.Fatalf("ws3 HEAD~1 = %q, want %q", got, baseA)
		}

		// Host repo must remain completely untouched.
		if got := runTestGit(t, hostRepo, "rev-parse", "HEAD"); got != hostHeadBefore {
			t.Fatalf("host repo HEAD changed: got %q, want %q", got, hostHeadBefore)
		}
		if status := runTestGit(t, hostRepo, "status", "--porcelain"); status != "" {
			t.Fatalf("host repo became dirty: %q", status)
		}
	})

	t.Run("credentials do not leak to unrelated host or repo during restore fetch", func(t *testing.T) {
		const (
			repo  = "owner/repo"
			token = "ghs_scoped_secret_no_leak"
		)
		srv := newAuthGitHTTPSServer(t, repo, token, true)
		baseA := srv.headSHA(t)
		srv.pushCommit(t, "main", "README.md", "upstream advance\n", "Advance main")

		for _, unrelatedURL := range []string{
			"https://other.example/" + repo + ".git",
			"https://github.com/owner/other-repo.git",
		} {
			t.Run(unrelatedURL, func(t *testing.T) {
				req := stepsRequest(Step{Name: "implement", Run: `true`})
				req.Repository = repo
				root := t.TempDir()
				ws, err := PrepareWorkspace(WorkspaceOptions{
					Request:     req,
					Root:        root,
					GitHubToken: token,
					Environment: srv.baseEnv(),
					Home:        filepath.Join(root, "home"),
				})
				if err != nil {
					t.Fatal(err)
				}
				// Create a shallow clone from bareDir (only has baseB), then repoint origin
				// to an unrelated host or repository.
				runTestGit(t, ws.Directory, "clone", "--quiet", "--depth=1", "file://"+srv.bareDir, ".")
				runTestGit(t, ws.Directory, "remote", "set-url", "origin", unrelatedURL)

				cp := &protocol.Checkpoint{
					FailedStep: "implement",
					BaseSHA:    baseA,
					HeadSHA:    "0000000000000000000000000000000000000000",
				}
				err = restoreCheckpoint(t.Context(), ws, cp, nil)
				if err == nil {
					t.Fatalf("expected restoreCheckpoint to fail against unrelated remote %s", unrelatedURL)
				}
				if leaked := srv.leakedAuthCount.Load(); leaked != 0 {
					t.Fatalf("credentials leaked to unrelated remote %s: %d authorized requests", unrelatedURL, leaked)
				}
			})
		}
	})

	t.Run("non-GitHub workspace ignores ambient GIT_CONFIG and github_repository var", func(t *testing.T) {
		req := stepsRequest(Step{Name: "implement", Run: `true`})
		req.Repository = ""
		req.Vars = map[string]string{"github_repository": "owner/repo"}
		root := t.TempDir()
		ws, err := PrepareWorkspace(WorkspaceOptions{
			Request: req,
			Root:    root,
			Environment: []string{
				"PATH=" + os.Getenv("PATH"),
				"GH_TOKEN=ambient_token",
				"GIT_CONFIG_COUNT=1",
				"GIT_CONFIG_KEY_0=core.worktree",
				"GIT_CONFIG_VALUE_0=/host",
			},
			Home: filepath.Join(root, "home"),
		})
		if err != nil {
			t.Fatal(err)
		}
		env := checkpointGitEnv(ws.Environment)
		for _, entry := range env {
			name, _, _ := strings.Cut(entry, "=")
			if name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
				t.Fatalf("unexpected GIT_CONFIG entry in checkpointGitEnv: %q", entry)
			}
		}
		fetchEnv := checkpointFetchGitEnv(env, ws)
		for _, entry := range fetchEnv {
			name, _, _ := strings.Cut(entry, "=")
			if name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
				t.Fatalf("unexpected GIT_CONFIG entry in non-GitHub checkpointFetchGitEnv: %q", entry)
			}
		}
	})

	t.Run("manual Workspace preserves only exact githubauth config and strips ambient overrides", func(t *testing.T) {
		ghEnv, err := githubauth.Environment(forge.Site{}, "ghs_manual_tok", "owner/repo")
		if err != nil {
			t.Fatal(err)
		}
		baseEnv := append([]string{
			"PATH=" + os.Getenv("PATH"),
			"GIT_DIR=/host/.git",
			"GIT_WORK_TREE=/host",
			"GIT_CONFIG_GLOBAL=/host/.gitconfig",
			"GIT_CONFIG_NOSYSTEM=0",
			"GIT_CONFIG_KEY_99=http.extraHeader",
			"GIT_CONFIG_VALUE_99=Authorization: Bearer stolen",
		}, ghEnv...)
		ws := Workspace{Directory: t.TempDir(), Control: t.TempDir(), Environment: baseEnv}
		sanitized := checkpointGitEnv(ws.Environment)
		fetchEnv := checkpointFetchGitEnv(sanitized, ws)

		fetchMap := make(map[string]string, len(fetchEnv))
		for _, entry := range fetchEnv {
			k, v, _ := strings.Cut(entry, "=")
			if _, dup := fetchMap[k]; dup {
				t.Fatalf("duplicate env key %q in fetchEnv", k)
			}
			fetchMap[k] = v
		}
		if fetchMap["GIT_CONFIG_GLOBAL"] != "/dev/null" || fetchMap["GIT_CONFIG_NOSYSTEM"] != "1" {
			t.Fatalf("host git config isolation lost: GLOBAL=%q NOSYSTEM=%q", fetchMap["GIT_CONFIG_GLOBAL"], fetchMap["GIT_CONFIG_NOSYSTEM"])
		}
		for _, forbidden := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_CONFIG_KEY_99", "GIT_CONFIG_VALUE_99"} {
			if _, ok := fetchMap[forbidden]; ok {
				t.Fatalf("forbidden env %q leaked into fetchEnv", forbidden)
			}
		}
		if fetchMap["GIT_CONFIG_COUNT"] == "" || fetchMap["GH_TOKEN"] != "ghs_manual_tok" {
			t.Fatalf("expected scoped githubauth config in fetchEnv, got %+v", fetchMap)
		}

		// Tampered GIT_CONFIG_KEY_0 in a manual Workspace without PrepareWorkspace must be rejected.
		tampered := append(append([]string(nil), baseEnv...), "GIT_CONFIG_KEY_0=core.worktree", "GIT_CONFIG_VALUE_0=/host")
		wsTampered := Workspace{Directory: ws.Directory, Control: ws.Control, Environment: tampered}
		tamperedFetch := checkpointFetchGitEnv(checkpointGitEnv(wsTampered.Environment), wsTampered)
		for _, entry := range tamperedFetch {
			k, _, _ := strings.Cut(entry, "=")
			if k == "GIT_CONFIG_COUNT" || strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
				t.Fatalf("tampered GIT_CONFIG entry survived into fetchEnv: %q", entry)
			}
		}
	})
}
