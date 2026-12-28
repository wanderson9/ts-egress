#!/bin/sh
# Run from the repository root after checking the embedded dashboard and docs.
set -eu
out=${1:?expected an empty directory for release archives}
digest=${2:?expected the verified OCI index digest}
case "$digest" in
    sha256:*) hex=${digest#sha256:} ;;
    *) echo "Expected a SHA-256 index digest" >&2; exit 1 ;;
esac
case "$hex" in
    *[!0-9a-f]*) echo "Invalid index digest" >&2; exit 1 ;;
esac
test "${#hex}" -eq 64 || { echo "Invalid index digest length" >&2; exit 1; }
tag=$(cat VERSION)
mkdir -p "$out"
entries=$(ls -A "$out")
test -z "$entries" || { echo "Output directory must be empty" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
image="ghcr.io/wanderson9/ts-egress@$digest"
sed "s|^    image: .*|    image: $image|" compose.release.yaml > "$out/compose.yaml"
sh scripts/check-compose.sh "$out/compose.yaml" "$image"
cp scripts/state-archive.py "$out/"
for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build \
        -tags=ts_omit_logtail,ts_omit_webclient -trimpath \
        -ldflags="-s -w -X ts-egress/internal/ui.releaseTag=$tag" \
        -o "$work/ts-egress" ./cmd/ts-egress
    tar -czf "$out/ts-egress-$tag-linux-$arch.tar.gz" \
        -C "$work" ts-egress -C "$PWD" README.md SECURITY.md CHANGELOG.md CONTRIBUTING.md \
        docs/security-review.md docs/index.html docs/operations.md docs/images/*.png docs/images/*.svg \
        scripts/state-archive.py LICENSE THIRD_PARTY_NOTICES.txt VERSION \
        -C "$out" compose.yaml
done
node docs/render.mjs --standalone "$out/ts-egress-$tag.html"
cd "$out"
sha256sum ./*.tar.gz ./*.html compose.yaml state-archive.py > SHA256SUMS
sha256sum -c SHA256SUMS
