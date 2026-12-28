package modpack

import "strings"

// DownloadFrom has the files of packs come from this address and no other. It
// is for tests only, which TestOnlyTestsReachInside checks.
func (m *Packs) DownloadFrom(address string) {
	m.packSources.scheme = "http"
	m.packSources.hosts = []string{strings.TrimPrefix(address, "http://")}
	m.packSources.redirects = nil
}
