#!/bin/sh
# Inspect the archive produced locally by build-release-image.sh. Reject a
# partial scan, including a scanner that silently picks the host architecture.
set -eu
archive=${1:?expected path to the locally built OCI archive}
tag=$(cat VERSION)
revision=${GITHUB_SHA:-$(git rev-parse HEAD)}
work=$(mktemp -d "$PWD/.image-review.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
layout="$work/oci"
mkdir "$layout"
tar -xf "$archive" -C "$layout"

# The top descriptor points at the exact index that the registry must receive.
index=$(jq -er '.manifests | select(length == 1) | .[0] |
    select(.mediaType == "application/vnd.oci.image.index.v1+json") |
    .digest | select(test("^sha256:[0-9a-f]{64}$"))' "$layout/index.json")
for blob in "$layout"/blobs/sha256/*; do
    printf '%s  %s\n' "${blob##*/}" "$blob"
done > "$work/blobs.sha256"
sha256sum -c "$work/blobs.sha256" >/dev/null
manifest="$layout/blobs/sha256/${index#sha256:}"
jq -e '(.manifests | map(.platform.os + "/" + .platform.architecture) | sort) ==
    ["linux/amd64", "linux/arm64"] and
    all(.manifests[]; .mediaType == "application/vnd.oci.image.manifest.v1+json" and
    (.digest | test("^sha256:[0-9a-f]{64}$")))' "$manifest" >/dev/null

for arch in amd64 arm64; do
    # Expose an OCI layout with a single platform, reusing the original blobs.
    mkdir "$layout/$arch"
    cp "$layout/oci-layout" "$layout/$arch/"
    ln -s ../blobs "$layout/$arch/blobs"
    jq --arg arch "$arch" '.manifests |= map(select(.platform.architecture == $arch))' \
        "$manifest" > "$layout/$arch/index.json"
    digest=$(jq -er '.manifests[0].digest' "$layout/$arch/index.json")
    config=$(jq -er '.config.digest' "$layout/blobs/sha256/${digest#sha256:}")
    echo "Scanning linux/$arch $digest"
    report="$work/$arch.json"
    docker run --rm --cap-drop ALL --security-opt no-new-privileges \
        --mount "type=bind,src=$layout,dst=/input,readonly" \
        aquasec/trivy:0.76.0@sha256:2416d1f74045b57274df1a340eee6b510cacd73c66a6ccb8da092b117eb7d222 \
        image --input "/input/$arch" --platform "linux/$arch" --scanners vuln \
        --no-progress --skip-version-check --format json --severity HIGH,CRITICAL > "$report"
    jq -r '.Results[].Vulnerabilities[]? |
        [.Severity, .VulnerabilityID, .PkgName, .InstalledVersion] | @tsv' "$report"
    jq -e --arg arch "$arch" --arg config "$config" --arg version "$tag" --arg rev "$revision" '
        .Metadata.ImageID == $config and .Metadata.ImageConfig.os == "linux" and
        .Metadata.ImageConfig.architecture == $arch and
        .Metadata.ImageConfig.config.Labels["org.opencontainers.image.version"] == $version and
        .Metadata.ImageConfig.config.Labels["org.opencontainers.image.revision"] == $rev and
        any(.Results[]; .Class == "os-pkgs") and
        any(.Results[]; .Type == "gobinary" and .Target == "usr/local/bin/ts-egress") and
        all(.Results[]; (.Vulnerabilities | length) == 0)' "$report" >/dev/null || {
        echo "Incomplete, mismatched or vulnerable linux/$arch image" >&2
        exit 1
    }
done

echo "Verified $index"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
    echo "digest=$index" >> "$GITHUB_OUTPUT"
    echo "checksum=$(sha256sum "$archive" | cut -d ' ' -f 1)" >> "$GITHUB_OUTPUT"
fi
