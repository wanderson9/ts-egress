# ts-egress

Publish selected HTTP services from a Tailscale network through a single Docker container or Linux binary. The gateway runs its own userspace Tailscale node. It needs a publicly reachable host and DNS records for the domains you serve.

**Visitors do not need Tailscale.** They reach each enabled service with the gateway's network permissions. Require application authentication or enable per-service Basic authentication for private content. The gateway provides neither an outbound tunnel to a hosted edge nor volumetric DDoS protection.

## Before upgrading from v0.2.3

These instructions cover the source tree. The published `v0.2.3` image in [compose.release.yaml](compose.release.yaml) predates the device checks and setup-token file. Build [compose.yaml](compose.yaml) to use the changes described here. The dashboard adds `+source` to the version for local builds.

1. Plan for downtime. Check that the gateway belongs to the intended tailnet. The first successful connection records its stable ID. Stop the gateway and [back up all state](#backup-and-recovery) before upgrading. Keep public ports closed during migration.
2. Keep the gateway unshared, restrict dashboard access in Tailscale policy and review the administrator list. Older versions can admit outside users through a shared gateway when open access is enabled.
3. Build and start the new version. **Verify and reselect each existing backend.** In Services, choose Edit, verify the host against Tailscale's device list, select it, then save changes. Older routes have no device ID and remain blocked even when marked enabled. Shared devices are ineligible. A control server that omits stable IDs cannot safely support these routes.
4. Review the enabled services and their authentication settings before reopening public ports. Test each public domain from an outside network.

For upgrades from before v0.2.2, check the empty-allowlist behavior below. Existing Basic passwords continue to work. Replace short passwords, and use `X-Forwarded-For` for client addresses.

## Run with Docker Compose

From the checkout, use Docker Engine 28 or later with the Compose plugin. [Older Docker releases can expose localhost ports to nearby hosts](https://docs.docker.com/engine/network/port-publishing/).

```sh
docker compose up -d --build
docker compose exec ts-egress cat /data/setup-token
```

| Host port or volume | Purpose |
| --- | --- |
| `127.0.0.1:8080` | Setup, local password changes and Tailscale reauthentication |
| `80/tcp` | Public HTTP redirects and ACME validation |
| `443/tcp` | Public HTTPS services |
| `/data` | Private persistent state, owned by UID and GID 10001 |

Keep port 8080 on host loopback. Docker listens on all interfaces **inside** the container. Do not use host networking, join the gateway bridge with untrusted containers, or publish the console through another proxy. Use a trusted browser and host. For remote setup, run `ssh -N -L 127.0.0.1:8080:127.0.0.1:8080 user@host`.

### Setup

1. Open [the local console](http://127.0.0.1:8080), enter the token and create a unique 12–72 byte local password. The token changes on each unclaimed start and is removed after setup. The older v0.2.3 release printed it in container logs. Treat those logs as sensitive.
2. Set a gateway name, administrator logins and the initial ACME contact. Read and accept the certificate terms. The contact cannot be edited here after connection starts. Update an existing account with the certificate authority.
3. Enable MagicDNS and [HTTPS certificates](https://tailscale.com/docs/how-to/set-up-https-certificates) in Tailscale. Choose a non-sensitive machine name. Issued certificate names appear in public Certificate Transparency logs. Follow the private sign-in link and verify the intended network.
4. On an authorized Tailscale device, open the gateway's private HTTPS dashboard. Add a public domain, device, port and upstream protocol. For HTTPS backends, the certificate must be trusted and match the upstream hostname. Review authentication before saving.
5. Point public DNS at the gateway host and allow inbound TCP 80 and 443. Test each domain from outside the tailnet. Remove unusable IPv6 records. Confirm an unauthenticated request to a protected service is rejected.

## Tailnet access policy

Give the gateway a dedicated tag. Allow only designated administrators to reach the dashboard on the gateway's **Tailscale** TCP port 443. Restrict outgoing access from the tag to the exact backend ports needed. The public and tailnet HTTPS listeners use separate network stacks.

Adapt this [grants](https://tailscale.com/docs/features/access-control/grants) example to your existing policy. Review all other grants and ACLs for broader access. Adding narrow grants does not remove an existing allow-all rule.

```json
{
  "groups": { "group:egress-admins": ["admin@example.com"] },
  "tagOwners": {
    "tag:ts-egress": ["autogroup:admin"],
    "tag:app-backend": ["autogroup:admin"]
  },
  "grants": [
    { "src": ["group:egress-admins"], "dst": ["tag:ts-egress"], "ip": ["tcp:443"] },
    { "src": ["tag:ts-egress"], "dst": ["tag:app-backend"], "ip": ["tcp:8080"] }
  ]
}
```

Set administrator logins before tagging the gateway. An untagged gateway with no list adopts its authorizing account. A tagged gateway with no list denies everyone unless you explicitly grant open access. Keep an explicit list. Dashboard callers must be untagged users in the same tailnet. Backend devices may be tagged.

The owner is bound to its Tailscale user ID at adoption. Other named logins bind on their first verified access. Remove departing administrators promptly. To authorize a replacement account, remove and save the old entry before adding its replacement, or use offline recovery with an explicit replacement list.

## Operation

- **Routing** supports exact domains, HTTP streaming and WebSockets. Use a Tailscale device name or address. Subnet destinations, wildcard domains and raw TCP or UDP forwarding are unsupported. Changing a route's target or credentials, disabling it or removing it ends its streams.
- **Status** distinguishes route enablement, Tailscale host state, an HTTP `HEAD /` check using the public Host header, and the cached certificate. A 401 or 405 confirms a response. None of these checks verifies public DNS or end-to-end availability.
- **Authentication** uses one optional shared Basic credential per service over HTTPS. New passwords are 12–72 bytes. The gateway stores bcrypt verifiers and consumes the Basic header. Ten failures limit that source for up to one minute.
- **Limits** allow 32 concurrent requests per IPv4 address or IPv6 /64, 256 per service and 512 overall. Idle reads and writes time out after 60 seconds. Send WebSocket heartbeats more often than that. Shared NAT clients share limits.
- **Activity** covers up to 24 hours and resets on restart. IP and CIDR blocks persist across restarts and affect new requests across services. Limits and blocks use the socket source. If Docker presents a common proxy address for IPv6 clients, configure native IPv6 networking before relying on client-level blocks.
- **Privacy** and key rotation are covered in [SECURITY.md](SECURITY.md). Optional country lookups disclose selected public client IPs to ipwho.is.

## Backup and recovery

Keep one instance per dedicated local volume. State requires file locking, mode 0700 for directories and 0600 for sensitive files. Do not use symlinks or hard links. Encrypt backups and restrict access. Never start a second gateway from a copy of a live node identity.

Stop the gateway before creating a consistent archive. These commands use the Compose project in the current directory and leave it stopped.

```sh
umask 077
mkdir -p backup
archive="backup/ts-egress-$(date -u +%Y%m%dT%H%M%SZ).tgz"
docker compose stop ts-egress &&
  docker compose run --rm --no-deps -T --entrypoint tar ts-egress -C /data -czf - . > "$archive" &&
  tar -tzf "$archive" >/dev/null
```

After a routine backup, run `docker compose start ts-egress`. For a source upgrade, run `docker compose up -d --build` with the same project and volume. A previously claimed gateway keeps its password and has no setup token.

Restore a **trusted, complete** archive into an empty volume. Keep the original project stopped. Block public traffic at the host until you have reviewed the restore. Choose a new project name and use it for every later Compose command. The following assumes the supplied named volume and the same source checkout. Review the restored administrators, routes and blocks before allowing public traffic.

```sh
archive=backup/your-verified-backup.tgz
docker compose stop ts-egress &&
  export COMPOSE_PROJECT_NAME=ts-egress-restored &&
  docker compose run --rm --no-deps -T --entrypoint sh ts-egress \
    -ec 'test -z "$(ls -A /data)" && tar -C /data -xzf -' < "$archive" &&
  docker compose up -d
```

Change the local password at [the password page](http://127.0.0.1:8080/password). For offline recovery, stop the service and enter a new password at the prompt. Add `-recover-admins admin@example.com` after `-recover-admin` to replace the Tailscale administrator list, clear previous user ID bindings and turn off open access. Omitting it preserves those settings.

```sh
docker compose stop ts-egress &&
  docker compose run --rm --no-deps ts-egress -state-dir /data -recover-admin &&
  docker compose start ts-egress
```

## Standalone binary

Linux amd64 and arm64 builds include the dashboard. Verify [release archives](https://github.com/wanderson9/ts-egress/releases) against SHA256SUMS and the build attestation with `gh attestation verify <archive> --repo wanderson9/ts-egress`. Match the instructions to your release.

Run `./ts-egress -state-dir ./data` with a dedicated unprivileged account and permission to bind ports 80 and 443. Setup defaults to `127.0.0.1:8080`. Read `./data/setup-token` on first run. Use `./ts-egress -help` for listener options. For password recovery, stop the process and run `./ts-egress -state-dir ./data -recover-admin`.

## Development and support

Use Go 1.27.5 or later and Node.js 24. Run `make build` for a native build, `make check` for local tests, and `make smoke` for isolated Docker startup, authentication, backup and recovery tests. The tagged Go suite runs two userspace Tailscale nodes against a local test control server with no enrollment credentials. See the [security review and pre-release checks](docs/security-review.md).

[Report security problems privately](SECURITY.md). For other [issues](https://github.com/wanderson9/ts-egress/issues), include the commit or version, platform, deployment method, expected behavior and a minimal sanitized example. Never post raw logs, login links, state files or credentials.
