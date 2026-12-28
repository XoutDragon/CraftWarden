package fakes

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"craftwarden/internal/platform"
)

// Velocity stands in for PaperMC's downloads of Velocity.
func Velocity(t *testing.T, in *platform.Installer) {
	t.Helper()
	jar := []byte("velocity")
	sum := sha256.Sum256(jar)
	var url string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v":
			_ = json.NewEncoder(w).Encode(map[string]any{"versions": map[string][]string{"4.0.0": {"4.4.1", "4.5.0-SNAPSHOT"}}})
		case "/v/versions/4.4.1/builds":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": 9, "channel": "STABLE", "downloads": map[string]any{
				"server:default": map[string]any{"url": url + "/velocity.jar",
					"checksums": map[string]string{"sha256": hex.EncodeToString(sum[:])}}}}})
		case "/velocity.jar":
			_, _ = w.Write(jar)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	url = srv.URL
	in.VelocityURL = url + "/v"
}
