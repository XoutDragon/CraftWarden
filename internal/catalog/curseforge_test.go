package catalog

import (
	"net/http"
	"testing"
)

func TestCurseKeyGoesOnlyToCurseForge(t *testing.T) {
	cf := NewCurseForge(t.TempDir())
	for address, want := range map[string]bool{
		"https://api.curseforge.com/v1": true, "https://edge.forgecdn.net/f": true, "https://mediafilez.forgecdn.net/f": true,
		"http://edge.forgecdn.net/f": false, "https://forgecdn.net.example.com/f": false, "https://evilforgecdn.net/f": false,
		"https://edge.forgecdn.net@example.com/f": false, "https://user@edge.forgecdn.net/f": false, "https://example.com/f": false,
	} {
		req, err := http.NewRequest("GET", address, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := cf.ours(req.URL); got != want {
			t.Errorf("%s: %v", address, got)
		}
	}
}
