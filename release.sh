#!/bin/sh
# Builds every release file into dist/. Usage: ./release.sh v0.2.0
set -eu
version=${1:?usage: ./release.sh VERSION}
rm -rf dist
rm -f bundled/*.cwplugin
mkdir dist

# The official plugins come first: the panel is built with their checksums, so
# that it only downloads exactly these. The example is not one of them.
entries=""
for dir in plugins/*/; do
	[ "$dir" = plugins/example/ ] && continue
	[ -f "${dir}plugin.json" ] || continue
	entry=$(go run . plugin pack --json --out dist "$dir")
	entries="${entries:+$entries,}$entry"
done
official=$(printf '[%s]' "$entries" | base64 | tr -d '\n')

# Each panel also carries the official plugins for its own system, so that they
# can be added without a download.
root=$(pwd)
trap 'rm -f "$root"/bundled/*.cwplugin' EXIT
for os in linux windows darwin; do
	for arch in amd64 arm64; do
		name=craftwarden-$os-$arch
		if [ "$os" = darwin ]; then name=craftwarden-macos-$arch; fi
		if [ "$os" = windows ]; then name=$name.exe; fi
		rm -f bundled/*.cwplugin
		for dir in plugins/*/; do
			[ "$dir" = plugins/example/ ] && continue
			[ -f "${dir}plugin.json" ] || continue
			# Checked above, and most can't be run here.
			go run . plugin pack --no-check --for "$os-$arch" --out bundled "$dir"
		done
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
			-ldflags "-s -w -X main.version=$version -X main.officialList=$official" -o "dist/$name" .
	done
done
cp LICENSE LICENSING.md THIRD-PARTY-NOTICES.txt dist/
cd dist
for f in *.cwplugin; do
	if [ -f "$f" ]; then sha256sum "$f" >>PLUGIN-SHA256SUMS; fi
done
sha256sum craftwarden-* >SHA256SUMS
