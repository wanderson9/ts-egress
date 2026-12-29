# ts-egress v0.3.0 handoff

**Keep the release untagged until hosted staging passes.** The application and packaging changes are in `9d5a26a`, `801eb87` and `d2815c0`. See the [verification record](docs/security-review.md#local-verification) for coverage and limitations.

## Completed locally

- [x] Ran `GOMAXPROCS=4 GOFLAGS=-p=2 make check`. Go vet, all race-test packages, all 84 frontend tests, formatting, build, notices and documentation checks passed. The embedded assets and HTML rebuilt without a diff.
- [x] Verified the local two-node Tailscale network, the private setup redirect and independent HTTP/2 stream timeouts in the full suite.
- [x] Verified first launch in Chrome against a disposable gateway. Device names reject leading and trailing hyphens. Unicode password rotation, login and sign-out passed. The 320-pixel dashboard handoff, approval and recovery screens used simulated tailnet status.
- [x] Used two browser sessions with test administrator identities and the Go handlers over HTTPS. A concurrent IP block closed the open confirmation. A stale HTTPS change returned 409 and left consent intact. Revocation cleared the editor and private data.
- [x] Restored an archive from the v0.2.3 storage code without live enrollment. The local login still worked and settings and routes were unchanged.
- [x] Ran the full Docker smoke suite on Linux arm64. Token rotation, state locking, restart, backup validation, restore and offline password recovery passed. The temporary volumes were removed.

## Before tagging

1. Check the [GitHub Actions runs](https://github.com/wanderson9/ts-egress/actions/workflows/ci.yml) for the exact commit. Both `test` and `container` must pass, including dependency checks and scans of both Linux images.
2. Complete the [hosted staging checklist](docs/security-review.md#checks-still-needed-on-a-staging-tailnet) on a disposable tailnet with a test domain. Verify grants, device approval, outsider denial, user revocation, key expiry, original-network recovery, backend replacement and an enrolled upgrade.
3. Confirm public IPv4 and IPv6, setup port isolation, real certificate issuance, redirects, authentication, Docker client addresses and stream closure from outside the test network.
4. Record the results. Follow the [release procedure](docs/security-review.md#publishing-a-release) and verify the published image digest, both platforms, Compose attachment, checksums and attestations.
