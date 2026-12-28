package sso

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// A visitor who leaves doesn't turn single sign-on off for the rest, and those
// who come at once share one lookup.
func TestDiscoveryOutlivesWhoAsked(t *testing.T) {
	var asked atomic.Int32
	release := make(chan struct{})
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL,
			"authorization_endpoint": srv.URL + "/a", "token_endpoint": srv.URL + "/t"})
	}))
	defer srv.Close()
	s := New(t.TempDir())

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.discover(gone, srv.URL); err == nil {
		t.Fatal("answered someone who left")
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := s.discover(context.Background(), srv.URL); err != nil {
				t.Error(err)
			}
		})
	}
	close(release)
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Error("asked", n, "times")
	}
}
