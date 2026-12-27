#!/bin/sh
# Run from the repository root after checking the embedded dashboard and docs.
set -eu
out=${1:?expected an empty directory for release archives}
tag=$(cat VERSION)
mkdir -p "$out"
entries=$(ls -A "$out")
test -z "$entries" || { echo "Output directory must be empty" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build \
        -tags=ts_omit_logtail,ts_omit_webclient -trimpath \
        -ldflags="-s -w -X ts-egress/internal/ui.releaseTag=$tag" \
        -o "$work/ts-egress" ./cmd/ts-egress
    tar -czf "$out/ts-egress-$tag-linux-$arch.tar.gz" \
        -C "$work" ts-egress -C "$PWD" README.md SECURITY.md CHANGELOG.md CONTRIBUTING.md \
        docs/security-review.md docs/index.html docs/operations.md docs/images/*.png docs/images/*.svg \
        compose.release.yaml LICENSE THIRD_PARTY_NOTICES.txt VERSION
done
node docs/render.mjs --standalone "$out/ts-egress-$tag.html"
cd "$out"
sha256sum ./*.tar.gz ./*.html > SHA256SUMS
sha256sum -c SHA256SUMS
