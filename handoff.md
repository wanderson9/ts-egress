# ts-egress v0.3.0 handoff

**Hold the release until the checks below pass.** The implementation is committed locally on `main` through `d2815c0`. The last tracked `origin/main` was `2decf75`. No fixes were pushed, tagged or published.

| Commit | Scope |
| --- | --- |
| `9d5a26a` | HTTPS consent checks on cached and resumed connections, private setup redirect |
| `801eb87` | Storage, sessions, Tailscale enrollment and device checks, proxy limits, dashboard and setup |
| `d2815c0` | Backup and restore, Compose checks, digest-pinned release files and documentation |

The frontend build, formatting and documentation checks passed. Focused tests covered storage fault injection, session revocation, global access changes, device checks and proxy limits. Earlier test counts and scan results in [the security review](docs/security-review.md) predate these commits.

## 1. Finish local verification

Run one suite at a time from the repository root. Concurrent builds and tests overloaded the host, and the final integrated run was interrupted. Use the [development prerequisites](CONTRIBUTING.md#local-checks), Python 3 and jq.

- [ ] Run `GOMAXPROCS=4 GOFLAGS=-p=2 make check`. This includes Go vet, race tests, frontend tests, a fresh embedded build, notices and documentation checks. Run `git diff --exit-code -- internal/ui/dist docs/index.html` afterward.
- [ ] Confirm `TestTailnetHandoffEnforcement` passes with the updated expectation that private `/setup` redirects to `/dashboard`. Earlier parallel runs also timed out in `TestLocalTailnet` and `TestHTTP2ResponseIdleTimeoutIsPerStreamAndProgressHasNoLifetimeCap`. Both packages passed in a later run before interruption. Investigate any repeat failures on an idle host.
- [ ] Verify the full setup UI suite. Three cases timed out under load and one timer assertion was adjusted. To isolate failures, run `npm --prefix web test -- --maxWorkers=1 --testTimeout=30000`.
- [ ] Run `make smoke` separately and confirm it ends with `Container checks passed`. The complete Docker run was interrupted. Standalone archive tests passed. Confirm token rotation, restart, locking, backup manifest checks, empty-volume restore and offline recovery work together. Check for leftover disposable `ts-egress-smoke-*` projects from the interrupted run before cleanup.

## 2. Recheck the built console

- [ ] Use disposable state and loopback ports. Chrome completed claim, Unicode password rotation, login and sign-out. It also reported an invalid device-name pattern. The pattern was corrected and rebuilt after that run. Repeat in Chrome, check for console errors, and verify that `ts-egress` is accepted while leading or trailing hyphens are rejected.
- [ ] Verify the explicit dashboard link and local sign-out at mobile width. Device approval and ownerless recovery were checked with simulated status replies. Confirm the real enrollment transitions on staging.
- [ ] With two administrator sessions, check that changing an IP block closes a stale confirmation. Check that changing enabled routes invalidates a pending HTTPS consent review. Confirm revoked access clears open editors and private data.

## 3. Stage and release

- [ ] Follow the [staging tailnet checklist](docs/security-review.md#checks-still-needed-on-a-staging-tailnet) with disposable accounts and a test domain. Verify grants, outside share denial, revocation, key expiry, wrong-network recovery, backend rename and device replacement. Verify a stopped v0.2.3 backup migrates safely.
- [ ] Check public IPv4 and IPv6, ACME issuance, cached TLS, authentication, WebSockets, Docker client IPs and isolation of the setup port and private dashboard. Keep production credentials and volumes out of these tests.
- [ ] After review, sync with the remote and run [CI](.github/workflows/ci.yml) on the exact release candidate, including dependency and image scans. Update the [verification record](docs/security-review.md#local-verification) and [changelog](CHANGELOG.md) with the results before tagging.
- [ ] Follow the [release checklist](docs/security-review.md#publishing-a-release). Verify both image platforms, the digest in the attached Compose file, archive checksums and attestations after publication.
