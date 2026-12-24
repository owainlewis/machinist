package githubapp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// fakeGitHub checks each request's JWT and answers like the GitHub API.
type fakeGitHub struct {
	t             *testing.T
	key           *rsa.PublicKey
	installed     map[string]int64
	lookups       atomic.Int32
	tokenRequests []map[string]any
	tokenStatus   int
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/users/") {
		f.lookups.Add(1)
		if r.Header.Get("Authorization") != "" {
			f.t.Errorf("the users API got an app JWT")
		}
		if r.URL.Path != "/users/machinistagent[bot]" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"login":"machinistagent[bot]","id":359318932,"type":"Bot"}`))
		return
	}
	f.checkJWT(r.Header.Get("Authorization"))
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		f.lookups.Add(1)
		_, _ = w.Write([]byte(`{"id":1,"slug":"machinistagent"}`))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
		f.lookups.Add(1)
		repository := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/installation")
		id, ok := f.installed[repository]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Errorf("token body: %v", err)
		}
		f.tokenRequests = append(f.tokenRequests, body)
		if f.tokenStatus != 0 {
			w.WriteHeader(f.tokenStatus)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_scoped","expires_at":"2030-01-01T00:00:00Z"}`))
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}
}

func (f *fakeGitHub) checkJWT(header string) {
	token, ok := strings.CutPrefix(header, "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		f.t.Errorf("authorization = %q", header)
		return
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(f.key, crypto.SHA256, digest[:], signature); err != nil {
		f.t.Errorf("JWT signature: %v", err)
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		IAT int64  `json:"iat"`
		EXP int64  `json:"exp"`
		ISS string `json:"iss"`
	}
	_ = json.Unmarshal(payload, &claims)
	if claims.ISS != "1234" || claims.EXP-claims.IAT > 10*60 || claims.EXP <= claims.IAT {
		f.t.Errorf("claims = %+v", claims)
	}
}

func newApp(t *testing.T) (*App, *fakeGitHub) {
	key := testKey(t)
	fake := &fakeGitHub{t: t, key: &key.PublicKey, installed: map[string]int64{"owner/repo": 42, "owner/other": 42}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return New(1234, key).WithBaseURL(server.URL, server.Client()), fake
}

func TestTokenIsScopedToTheRunsRepository(t *testing.T) {
	app, fake := newApp(t)
	token, err := app.Token(t.Context(), "owner/repo")
	if err != nil || token != "ghs_scoped" {
		t.Fatalf("token = %q, err = %v", token, err)
	}
	body := fake.tokenRequests[0]
	if repositories, _ := json.Marshal(body["repositories"]); string(repositories) != `["repo"]` {
		t.Fatalf("repositories = %s", repositories)
	}
	permissions, _ := body["permissions"].(map[string]any)
	if len(permissions) != len(Permissions) || permissions["contents"] != "write" || permissions["checks"] != "read" || permissions["workflows"] != nil || permissions["administration"] != nil {
		t.Fatalf("permissions = %v", permissions)
	}
}

func TestTokenRemembersTheInstallation(t *testing.T) {
	app, fake := newApp(t)
	for range 3 {
		if _, err := app.Token(t.Context(), "owner/repo"); err != nil {
			t.Fatal(err)
		}
	}
	if fake.lookups.Load() != 1 || len(fake.tokenRequests) != 3 {
		t.Fatalf("lookups = %d, tokens = %d", fake.lookups.Load(), len(fake.tokenRequests))
	}
}

func TestTokenNamesAMissingInstallation(t *testing.T) {
	app, _ := newApp(t)
	if _, err := app.Token(t.Context(), "owner/elsewhere"); err == nil || !strings.Contains(err.Error(), "not installed on owner/elsewhere") {
		t.Fatalf("error = %v", err)
	}
}

func TestTokenForgetsAnInstallationGitHubRefuses(t *testing.T) {
	app, fake := newApp(t)
	fake.tokenStatus = http.StatusUnprocessableEntity
	if _, err := app.Token(t.Context(), "owner/repo"); err == nil || !strings.Contains(err.Error(), "Resource not accessible") {
		t.Fatalf("error = %v", err)
	}
	fake.tokenStatus = 0
	if _, err := app.Token(t.Context(), "owner/repo"); err != nil {
		t.Fatal(err)
	}
	if fake.lookups.Load() != 2 {
		t.Fatalf("lookups = %d", fake.lookups.Load())
	}
}

func TestTokenRejectsARepositoryThatIsNotOwnerSlashName(t *testing.T) {
	app, fake := newApp(t)
	for _, repository := range []string{
		"",
		"owner",
		"owner/repo/extra",
		"../repo",
		"owner/..",
		"owner/repo?x=1",
		"owner/foo..bar",
		"foo..bar/repo",
		"owner/repo..",
		"owner/.github..",
	} {
		if _, err := app.Token(t.Context(), repository); err == nil || !strings.Contains(err.Error(), "invalid repository") {
			t.Fatalf("Token(%q): error = %v", repository, err)
		}
		if _, err := app.CachedToken(t.Context(), repository); err == nil || !strings.Contains(err.Error(), "invalid repository") {
			t.Fatalf("CachedToken(%q): error = %v", repository, err)
		}
		if err := app.Installed(t.Context(), repository); err == nil || !strings.Contains(err.Error(), "owner/name") {
			t.Fatalf("Installed(%q): error = %v", repository, err)
		}
	}
	if fake.lookups.Load() != 0 || len(fake.tokenRequests) != 0 {
		t.Fatalf("expected no outbound GitHub API requests, got lookups=%d tokenRequests=%d", fake.lookups.Load(), len(fake.tokenRequests))
	}
}

func TestLoadReadsPKCS1AndPKCS8Keys(t *testing.T) {
	key := testKey(t)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{
		"pkcs1": {Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)},
		"pkcs8": {Type: "PRIVATE KEY", Bytes: pkcs8},
	} {
		path := filepath.Join(t.TempDir(), name+".pem")
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(1, path); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestLoadRejectsAFileThatIsNotAKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(1, path); err == nil || !strings.Contains(err.Error(), "not a PEM file") {
		t.Fatalf("error = %v", err)
	}
	if _, err := Load(1, filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("a missing key file loaded")
	}
}

func TestCachedTokenIsReusedUntilItNearlyExpires(t *testing.T) {
	app, fake := newApp(t)
	for range 2 {
		if token, err := app.CachedToken(t.Context(), "owner/repo"); err != nil || token != "ghs_scoped" {
			t.Fatalf("token = %q, err = %v", token, err)
		}
	}
	if len(fake.tokenRequests) != 1 {
		t.Fatalf("token requests = %d", len(fake.tokenRequests))
	}
	// The fake's tokens expire at 2030-01-01. Five minutes before is too close.
	app.now = func() time.Time { return time.Date(2029, 12, 31, 23, 55, 0, 0, time.UTC) }
	if _, err := app.CachedToken(t.Context(), "owner/repo"); err != nil {
		t.Fatal(err)
	}
	if len(fake.tokenRequests) != 2 {
		t.Fatalf("token requests = %d", len(fake.tokenRequests))
	}
}

func TestTokenIsAlwaysNew(t *testing.T) {
	app, fake := newApp(t)
	for range 2 {
		if _, err := app.Token(t.Context(), "owner/repo"); err != nil {
			t.Fatal(err)
		}
	}
	if len(fake.tokenRequests) != 2 {
		t.Fatalf("token requests = %d", len(fake.tokenRequests))
	}
}

// Commits made with the app's tokens name its bot account, so GitHub shows
// the app, not a person, as their author.
func TestIdentityIsTheAppsBotAccount(t *testing.T) {
	app, fake := newApp(t)
	for range 2 {
		identity, err := app.Identity(t.Context())
		if err != nil || identity != (Identity{Slug: "machinistagent", Name: "machinistagent[bot]", Email: "359318932+machinistagent[bot]@users.noreply.github.com"}) {
			t.Fatalf("identity = %+v, err = %v", identity, err)
		}
	}
	if lookups := fake.lookups.Load(); lookups != 2 {
		t.Fatalf("looked up %d times, want 2 (the app and its bot user, once)", lookups)
	}
}

func TestInstalledSaysWhyTheAppCannotReachARepository(t *testing.T) {
	app, fake := newApp(t)
	if err := app.Installed(t.Context(), "owner/repo"); err != nil {
		t.Fatal(err)
	}
	// Removing the app from a repository shows up at once, even after a
	// token for it was cached.
	if _, err := app.Token(t.Context(), "owner/repo"); err != nil {
		t.Fatal(err)
	}
	delete(fake.installed, "owner/repo")
	if err := app.Installed(t.Context(), "owner/repo"); err == nil {
		t.Fatal("a removed installation still counted as installed")
	}
	if err := app.Installed(t.Context(), "owner/missing"); err == nil || !strings.Contains(err.Error(), "not installed on owner/missing") {
		t.Fatalf("err = %v", err)
	}
	if err := app.Installed(t.Context(), "not a repo"); err == nil || !strings.Contains(err.Error(), "owner/name") {
		t.Fatalf("err = %v", err)
	}
	if url := (Identity{Slug: "machinistagent"}).InstallURL(); url != "https://github.com/apps/machinistagent/installations/new" {
		t.Fatalf("url = %s", url)
	}
}

func TestCommunityRepositoryToken(t *testing.T) {
	app, fake := newApp(t)
	fake.installed["owner/.github"] = 42
	fake.installed["org.name/repo.name"] = 42
	if err := app.Installed(t.Context(), "owner/.github"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Token(t.Context(), "owner/.github"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.CachedToken(t.Context(), "org.name/repo.name"); err != nil {
		t.Fatal(err)
	}
	if repos, _ := json.Marshal(fake.tokenRequests[0]["repositories"]); string(repos) != `[".github"]` {
		t.Fatalf("repositories = %s", repos)
	}
}

// workflows write is asked for only after the operator opts in, never for the
// control plane's own token, and a refusal is reported instead of hidden.
func TestAllowWorkflowEditsIsOptIn(t *testing.T) {
	level := func(fake *fakeGitHub) any {
		permissions, _ := fake.tokenRequests[len(fake.tokenRequests)-1]["permissions"].(map[string]any)
		return permissions["workflows"]
	}
	app, fake := newApp(t)
	if _, err := app.Token(t.Context(), "owner/repo"); err != nil || level(fake) == "write" {
		t.Fatalf("by default: workflows = %v, err = %v", level(fake), err)
	}
	app.AllowWorkflowEdits()
	if _, err := app.Token(t.Context(), "owner/repo"); err != nil || level(fake) != "write" {
		t.Fatalf("opted in: workflows = %v, err = %v", level(fake), err)
	}
	if _, err := app.CachedToken(t.Context(), "owner/repo"); err != nil || level(fake) == "write" {
		t.Fatalf("control plane: workflows = %v, err = %v", level(fake), err)
	}
	fake.tokenStatus = http.StatusUnprocessableEntity
	before := len(fake.tokenRequests)
	if _, err := app.Token(t.Context(), "owner/repo"); err == nil || len(fake.tokenRequests) != before+1 {
		t.Fatalf("refused: err = %v after %d requests", err, len(fake.tokenRequests)-before)
	}
	if Permissions["workflows"] == "write" {
		t.Fatal("the default permissions changed")
	}
}
