package agentrunner

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientPostWithTimeoutFallsBackToDefaultTimeout(t *testing.T) {
	unblock := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer server.Close()
	defer close(unblock)

	client := NewClient(server.URL, "tok")
	client.timeout = 80 * time.Millisecond

	start := time.Now()
	err := client.PostWithTimeout(context.Background(), 0, "/slow", map[string]string{"a": "b"}, nil)
	if err == nil {
		t.Fatal("expected timeout error when timeout <= 0 falls back to client.timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("PostWithTimeout took %s, expected fallback to client.timeout", elapsed)
	}
}

func TestClientPostDrainsBodyForKeepAliveWhenOutputNil(t *testing.T) {
	var newConns atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	server.Start()
	defer server.Close()

	client := NewClient(server.URL, "tok")
	client.http = server.Client()

	for range 3 {
		if err := client.Post(t.Context(), "/ok", map[string]string{"a": "b"}, nil); err != nil {
			t.Fatalf("Post failed: %v", err)
		}
	}
	if got := newConns.Load(); got != 1 {
		t.Fatalf("expected HTTP keep-alive reuse (1 connection), got %d new connections", got)
	}
}
