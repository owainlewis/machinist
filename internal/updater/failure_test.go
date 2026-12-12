package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateFailureModes(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "machinist")
	if err := os.WriteFile(executable, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Unsupported OS and architecture.
	if _, err := Update(t.Context(), Options{Version: "v1.2.3", Current: "v1.0.0", Executable: executable, GOOS: "windows", GOARCH: "amd64"}); err == nil || !strings.Contains(err.Error(), "unsupported operating system") {
		t.Fatalf("unsupported OS err = %v", err)
	}
	if _, err := Update(t.Context(), Options{Version: "v1.2.3", Current: "v1.0.0", Executable: executable, GOOS: "linux", GOARCH: "386"}); err == nil || !strings.Contains(err.Error(), "unsupported architecture") {
		t.Fatalf("unsupported arch err = %v", err)
	}

	// HTTP 500 on latest release metadata.
	errServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	defer errServer.Close()
	if _, err := Update(t.Context(), Options{Current: "v1.0.0", Executable: executable, Client: errServer.Client(), APIBase: errServer.URL}); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("HTTP 500 err = %v", err)
	}

	// Invalid JSON on latest release metadata.
	badJSONServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "{not-json")
	}))
	defer badJSONServer.Close()
	if _, err := Update(t.Context(), Options{Current: "v1.0.0", Executable: executable, Client: badJSONServer.Client(), APIBase: badJSONServer.URL}); err == nil || !strings.Contains(err.Error(), "decode latest release") {
		t.Fatalf("bad JSON err = %v", err)
	}

	// Response exceeding download size limit.
	bigServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 16))
	}))
	defer bigServer.Close()
	if _, err := download(t.Context(), bigServer.Client(), bigServer.URL, 8); err == nil || !strings.Contains(err.Error(), "exceeds 8 bytes") {
		t.Fatalf("oversized download err = %v", err)
	}

	// checksumFor errors: missing archive and invalid hex.
	if _, err := checksumFor([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  other.tar.gz\n"), "machinist.tar.gz"); err == nil || !strings.Contains(err.Error(), "does not contain") {
		t.Fatalf("missing checksum err = %v", err)
	}
	if _, err := checksumFor([]byte("nothex  machinist.tar.gz\n"), "machinist.tar.gz"); err == nil || !strings.Contains(err.Error(), "invalid checksum") {
		t.Fatalf("invalid checksum err = %v", err)
	}

	// extractBinary errors: corrupt gzip, missing machinist entry, non-regular machinist dir.
	if _, err := extractBinary([]byte("not-gzip")); err == nil || !strings.Contains(err.Error(), "open release archive") {
		t.Fatalf("corrupt gzip err = %v", err)
	}
	var emptyTar bytes.Buffer
	gz := gzip.NewWriter(&emptyTar)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "README.md", Mode: 0o644, Size: 2})
	_, _ = tw.Write([]byte("hi"))
	_ = tw.WriteHeader(&tar.Header{Name: "machinist", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.Close()
	_ = gz.Close()
	if _, err := extractBinary(emptyTar.Bytes()); err == nil || !strings.Contains(err.Error(), "does not contain machinist") {
		t.Fatalf("missing binary err = %v", err)
	}
}

func TestUpdateReplacesSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	realBin := filepath.Join(dir, "machinist-real")
	linkBin := filepath.Join(dir, "machinist")
	if err := os.WriteFile(realBin, []byte("old-bin"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, linkBin); err != nil {
		t.Fatal(err)
	}

	newBin := []byte("new-bin")
	archive := testArchive(t, newBin)
	digest := sha256.Sum256(archive)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/checksums.txt"):
			fmt.Fprintf(w, "%x  machinist_1.2.3_linux_amd64.tar.gz\n", digest)
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	if _, err := Update(t.Context(), Options{
		Version:     "v1.2.3",
		Current:     "v1.0.0",
		Executable:  linkBin,
		GOOS:        "linux",
		GOARCH:      "amd64",
		Client:      server.Client(),
		ReleaseBase: server.URL,
	}); err != nil {
		t.Fatalf("Update symlink: %v", err)
	}
	got, err := os.ReadFile(realBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, newBin) {
		t.Fatalf("target binary = %q, want %q", got, newBin)
	}
	info, err := os.Stat(realBin)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable permissions, got %o", info.Mode().Perm())
	}
}
