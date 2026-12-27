#!/bin/sh
# Build both platforms in one OCI archive. The publisher only copies this archive.
set -eu
out=${1:?expected path for OCI archive}
tag=$(cat VERSION)
revision=${GITHUB_SHA:-$(git rev-parse HEAD)}
printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'
docker buildx build \
    --platform linux/amd64,linux/arm64 \
    --build-arg "RELEASE_TAG=$tag" \
    --label "org.opencontainers.image.source=https://github.com/wanderson9/ts-egress" \
    --label "org.opencontainers.image.version=$tag" \
    --label "org.opencontainers.image.revision=$revision" \
    --label "org.opencontainers.image.licenses=MIT" \
    --provenance=false \
    --output "type=oci,dest=$out" .
