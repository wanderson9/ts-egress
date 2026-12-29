# Pre-release security review

Reviewed the source tree starting at `fbe509e` (v0.2.3). This is a maintainer-facing code review and local verification record. Findings below describe changes in this checkout. They do not certify the published image, any deployed instance or Tailscale itself.

## Release decision

**Schedule a migration window.** Routes from v0.2.3 remain blocked until an administrator explicitly selects each backend device. The first connection after upgrade binds the stored configuration to its current tailnet. Verify the network before startup, preserve a complete stopped backup and keep public ports closed until the route review is complete. See [upgrade instructions](../README.md#before-upgrading-from-v023).

## Findings and changes

Priority reflects the consequence of a failure in the intended deployment. It is not a CVSS score.

| Priority | Finding | Current behavior and evidence |
| --- | --- | --- |
| High | Network reachability and a login string were insufficient evidence of administrator identity, particularly around sharing, open access and reassigned logins. | The gateway compares the stored tailnet ID, current peer, source address, WhoIs user, tags, expiry, sharing indicators and MagicDNS namespace. Named users bind to stable IDs. See [identity checks](../cmd/ts-egress/trust.go) and [administrator tests](../internal/setup/admin_allowlist_test.go). |
| High | A replacement device could inherit public traffic when a name or IP was reused. Open streams and pooled connections could survive identity changes. | Routes and probes use a saved device ID. Dials check the network and endpoints before HTTP or TLS bytes are sent. Pools are separated by device. Logout retires tracked connections. [Local network test](../cmd/ts-egress/tsnet_integration_test.go) and [transport tests](../internal/gateway/identity_test.go). |
| High | Setup credentials could appear in logs. A second process or a partial restore could undermine recovery. | Private rotating token, restricted state tree, directory lock, no claim over orphaned state, and a narrow Docker build context. [State tests](../internal/setup/state_test.go) and [Docker checks](../scripts/smoke.sh). |
| High | Public requests could carry ambiguous routing, identity or authorization metadata. | Exact routes, Host and TLS name checks, rejected forward tunnels, filtered proxy identity headers, removed request trailers, and route revalidation after password checks. [Request tests](../internal/gateway/security_test.go). |
| Medium | Local setup and dashboard responsibilities overlapped. A stale browser draft could overwrite a newer revision. | Local service management is denied, authorization links stay local and settings remain sealed after enrollment. Both management listeners check browser origins. The editor preserves its initial revision and lists affected domains before saving. [Browser boundary](../internal/ui/security.go) and [save tests](../web/src/DashboardSave.test.tsx). |
| Medium | A certificate file or an old service response could be mistaken for current availability. | Check both autocert key-pair variants, hostname and validity dates. Separate the selected device, service response and certificate state. Discard obsolete probes. [Certificate tests](../internal/gateway/health_cache_test.go). |
| High | A directory sync error after file replacement could leave the gateway running a different access policy from the one it would load at restart. | File replacement commits the live policy and advances the revision. The console warns when persistence is uncertain. [Settings tests](../internal/setup/storage_test.go) and [routing tests](../internal/gateway/storage_test.go). |
| Medium | An open confirmation could act on another administrator’s changes. | The server checks the reviewed revision for [IP blocks](../internal/gateway/blocks_test.go) and [public HTTPS changes](../internal/setup/public_https_test.go). |
| Medium | Disabling country lookups could leave pending work and cached answers. A blocked range could look like an individual block. | Cancellation and cache clearing on opt-out, with range-specific activity results. [Lookup tests](../internal/gateway/geo_test.go) and [block tests](../internal/gateway/blocks_test.go). |
| Medium | Automatic dependency approvals and container scanning held more authority than necessary. | Patch-only same-repository Dependabot checks, a read-only scan archive in place of the Docker socket, frontend vulnerability checks and release image version validation. No workflow consumes public issue text. [Workflows](../.github/workflows). |

## Local verification

The application at `d2815c0` passed `make check`, including Go vet, the release-tagged race suite, all 84 UI tests, the frontend build, notices and documentation checks. The rebuilt embedded assets and HTML matched the checked-in files. All enrollment data was disposable.

- Chrome exercised the local console, device-name validation, Unicode passwords, rotation and sign-out. At 320 pixels the handoff and recovery screens used simulated Tailscale replies.
- Two Chrome sessions used the Go dashboard handlers over loopback HTTPS with test identities. A concurrent block closed the pending dialog. Changing a route invalidated a pending certificate consent change. Removing an administrator cleared the open editor and route data on refresh.
- Two real userspace Tailscale nodes, a local coordination server, DERP relay and STUN responder. Verified persistent identity after restart and dashboard authorization using WhoIs on the actual connection, including a conflicting identity header, an unlisted user and a tagged caller. The test dashboard used HTTP inside the test tailnet because the local control server cannot issue HTTPS certificates.
- An isolated HTTPS client using a trusted test certificate. A legacy route stayed blocked until a verified administrator selected its device. The gateway challenged unauthenticated requests, consumed Basic credentials and stripped a forged identity header before sending traffic to the tagged service. Changing the backend's network namespace and retiring existing connections denied further traffic.
- A restored archive written by the v0.2.3 storage code retained the local password, named administrator and enabled password-protected route. Settings and route files were byte-for-byte unchanged after startup. The local route API returned HTTP 403, and no new setup token appeared. This check used an unenrolled gateway.
- The [container smoke suite](../scripts/smoke.sh) passed on Linux arm64 with disposable volumes and loopback ports. It covered startup, permissions, token replacement, locking, session invalidation, backup checks, restore and offline recovery. It rejected a modified manifest and refused to restore over existing state.

### Earlier checks during development

These results predate the final changes. Review the [CI jobs](../.github/workflows/ci.yml) on the exact commit being considered for release.

- Linux amd64 and arm64 cross-builds and `govulncheck`. Verified archive contents, source and release version labels, Compose configuration and workflow syntax. Docker startup, file permissions, token replacement, exclusive locking, password recovery, restart and backup restoration on Linux arm64. The Docker build passed in a 2 GB VM after limiting compiler parallelism.
- Trivy checked the Alpine packages and Go binary in each Linux amd64 and arm64 release candidate image. Neither scan reported High or Critical vulnerabilities, including unfixed entries. Gitleaks scanned reachable Git history. Scanner results are time-specific and cannot establish the absence of vulnerabilities or previously published data.

## Checks still needed on a staging tailnet

Use a dedicated network, test domain, disposable accounts and non-sensitive services. Complete these before publishing a release containing the changes.

1. Apply the intended [tailnet grants](operations.md#tailnet-access-policy). Confirm the tagged gateway reaches only approved ports. Check that a listed human administrator can use the private dashboard and an unlisted user, a tagged device and an outside share recipient cannot. Revoke any temporary shares.
2. Verify that the hosted control plane supplies stable IDs and the expected WhoIs and MagicDNS fields. Reauthenticate to the original tailnet after key expiry. Confirm a different network cannot inherit the configuration. Check that the administrator list and device bindings survive recovery.
3. Start from a stopped backup of an older installation. Confirm legacy routes are blocked. Verify and select a backend, test its public hostname, then replace that device while retaining its name. Confirm no traffic reaches the replacement until explicitly selected.
4. From outside the network, verify the setup port and private dashboard are unreachable. Test public DNS on IPv4 and IPv6, automatic issuance, trusted TLS, HTTP redirects, unauthenticated rejection where required and WebSocket closure on disable or logout. Verify the client IP observed behind the intended Docker network.

## Publishing a release

The source version, application version and Compose image target `v0.3.0`. This does not publish a container or binary. After staging, [review the migration steps](../README.md#before-upgrading-from-v023), finalize the [changelog](../CHANGELOG.md) and verify the required checks on the exact commit you intend to tag.

Before tagging, confirm that the version tag rules, immutable releases, private vulnerability reporting and dependency alerts remain enabled. After the release workflow finishes, check the published index digest, both platforms, archive checksums and attestations.

## Handling public reports

Treat issue text, links, archives, Compose files and reproduction steps as untrusted. Reproduce problems in an isolated project with disposable state and no production credentials. Keep the Docker socket, personal Tailscale state and release tokens out of that environment. Never interpolate issue text into shell commands or give issue-triggered jobs privileged runners. If someone posts an active credential, arrange private disclosure and prompt revocation. Editing the issue alone cannot invalidate copies.

See [security operations](../SECURITY.md) for the limits of map freshness, incident response and key rotation.
