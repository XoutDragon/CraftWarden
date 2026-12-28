package extension

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"craftwarden/internal/fakes"
)

// A build may carry an official plugin, only know where to download it, or
// neither, and it is listed each way.
func TestOfficialPluginsAreAlwaysListed(t *testing.T) {
	m, p, admin := pluginPanel(t)
	list := func() (out []OfficialPlugin) {
		t.Helper()
		w := p.Do("GET", "/api/plugins/official", "", admin)
		want(t, w, 200)
		must(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	m.plugins.release.Files = fstest.MapFS{"plugins/discord/plugin.json": {Data: []byte(`{"name": "Bridge", "version": "0.9.0", "description": "Chat."}`)}}

	got := list()
	if len(got) != 1 || got[0].ID != "discord" || got[0].Name != "Bridge" || got[0].Problem == "" {
		t.Fatalf("without it: %+v", got)
	}
	if w := p.Do("POST", "/api/plugins/fetch", `{"id":"discord"}`, admin); w.Code != 409 || !strings.Contains(w.Body.String(), "without it") {
		t.Errorf("adding what isn't there: %d %s", w.Code, w.Body)
	}

	m.plugins.release.Bundled = fstest.MapFS{"discord.cwplugin": {Data: fakes.PluginPackage(t, fakes.PluginManifest("discord"), "ok")}}
	if got = list(); got[0].Problem != "" {
		t.Fatalf("carried: %+v", got)
	}
	// Asking again and again takes no more places.
	for range maxPluginUploads + 1 {
		want(t, p.Do("POST", "/api/plugins/fetch", `{"id":"discord"}`, admin), 502) // the fake's version is not the list's
	}
	m.plugins.release.Files = fstest.MapFS{"plugins/discord/plugin.json": {Data: []byte(`{"name": "Bridge", "version": "1.0.0"}`)}}
	for range maxPluginUploads + 1 {
		want(t, p.Do("POST", "/api/plugins/fetch", `{"id":"discord"}`, admin), 200)
	}

	// The release's own list comes before plugin.json's.
	entries, _ := json.Marshal([]OfficialPlugin{{ID: "discord", Name: "Listed", Version: "2.0.0", SHA256: "ab"}})
	m.plugins.release.Official = base64.StdEncoding.EncodeToString(entries)
	m.plugins.release.Bundled = nil
	if got = list(); len(got) != 1 || got[0].Name != "Listed" || got[0].Problem != "" {
		t.Errorf("to download: %+v", got)
	}
}
