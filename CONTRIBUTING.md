# Contributing to ts-egress

[Report security issues privately](SECURITY.md#report-a-vulnerability). For other [bug reports](https://github.com/wanderson9/ts-egress/issues/new/choose), include the version or commit, operating system, deployment method, expected result and steps to reproduce. Use fictional domains and addresses. Keep logs, login links, credentials and state files out of issues and pull requests.

## Local checks

Use Go 1.27.5, Node.js 24 and Docker with Compose. Run commands from the repository root.

| Command | Purpose |
| --- | --- |
| `make build` | Rebuild the embedded dashboard and compile `bin/ts-egress`. |
| `make check` | Run vet, Go race tests, frontend checks and the documentation and notices checks. |
| `make smoke` | Exercise the container on temporary loopback ports with disposable volumes. |
| `make notices` | Regenerate [dependency notices](THIRD_PARTY_NOTICES.txt) after Go or web dependencies change. |
| `make docs` | Rebuild the [HTML guide](docs/index.html) from the Markdown files. |

Include a regression test for behavior changes. Commit the generated files in `internal/ui/dist` with frontend changes. The Go integration suite uses a local control server and two userspace Tailscale nodes. It needs no production enrollment key. Keep live tailnet state separate from tests.

## Screenshots and diagrams

After changing the dashboard, run `make frontend` and `make docs`, then `npm --prefix docs run screenshots`. The capture script opens Chrome with a temporary profile, serves the embedded UI from memory and intercepts requests with sample responses. Set `CHROMIUM_PATH` to use another Chromium executable. Review the desktop and mobile screenshots before committing them.

The diagrams in [docs/images](docs/images) are SVG source. Check both color schemes. Open `docs/index.html` directly in a browser to review the guide. To embed every image in a single file, run `node docs/render.mjs --standalone /tmp/ts-egress.html` after `make docs`.

## Releases

Review the [staging checklist](docs/security-review.md#checks-still-needed-on-a-staging-tailnet) on a disposable tailnet. Match `VERSION`, `internal/ui/version.go` and `compose.release.yaml`. Update the changelog and upgrade instructions before tagging a tested commit.

The release workflow builds one OCI archive, checks its Linux amd64 and arm64 images and copies it to GHCR without rebuilding. It also packages Linux binaries, checksums and attestations. If a release stops at a draft, investigate before retrying. Never move a published version tag.
