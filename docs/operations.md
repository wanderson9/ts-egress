# Operating ts-egress

[Quick start](../README.md#quick-start) · [Tailnet access policy](#tailnet-access-policy) · [Backup and recovery](#backup-and-recovery) · [Linux binary](#standalone-binary)

## Docker networking and storage

| Host port or volume | Purpose |
| --- | --- |
| `127.0.0.1:8080` | Setup, local password changes and Tailscale reauthentication |
| `80/tcp` | Public HTTP redirects and ACME validation |
| `443/tcp` | Public HTTPS services |
| `/data` | Private persistent state, owned by UID and GID 10001 |

Keep port 8080 on host loopback. The console listens on all interfaces **inside** the container. Do not use host networking, join the gateway bridge with untrusted containers, or publish the console through another proxy. Use a trusted browser and host. For remote setup, run `ssh -N -L 127.0.0.1:8080:127.0.0.1:8080 user@host`.

The container uses a userspace Tailscale client. It needs no host Tailscale socket, TUN device or privileged mode. Keep the supplied Docker network private and attach one persistent volume at `/data`. The Docker daemon and anyone with host root access can read it.

For a prebuilt image, download `compose.release.yaml` from the matching [release tag](https://github.com/wanderson9/ts-egress/releases). Save it as `compose.yaml` in a new directory. Check the tag against the release notes, then run `docker compose up -d`. Use the same directory and project name for later commands. Follow the setup instructions from that tag. Older builds differ.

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

## Service behavior

- The proxy supports exact domains, HTTP streaming and WebSockets. Use a Tailscale device name or address. Subnet destinations, wildcard domains and raw TCP or UDP forwarding are unsupported. Changing a route's target or credentials, disabling it or removing it ends its streams.
- The dashboard distinguishes route enablement, Tailscale host state, an HTTP `HEAD /` check using the public Host header, and the cached certificate. A 401 or 405 confirms a response. None of these checks verifies public DNS or end-to-end availability.
- Each service supports one optional shared Basic credential over HTTPS. New passwords are 12–72 bytes. The gateway stores bcrypt verifiers and consumes the Basic header. Ten failures limit that source for up to one minute.
- The gateway allows 32 concurrent requests per IPv4 address or IPv6 /64, 256 per service and 512 overall. Idle reads and writes time out after 60 seconds. Send WebSocket heartbeats more often than that. Shared NAT clients share limits.
- Client activity covers up to 24 hours and resets on restart. IP and CIDR blocks persist across restarts and affect new requests across services. Limits and blocks use the socket source. If Docker presents a common proxy address for IPv6 clients, configure native IPv6 networking before relying on client-level blocks.
- For privacy settings and key rotation, see [the security policy](../SECURITY.md). Optional country lookups disclose selected public client IPs to ipwho.is.

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| No setup token | A claimed gateway removes the token. Sign in on the host or use [offline recovery](#backup-and-recovery). For a new installation, check that Compose started and mounted the intended volume. |
| Dashboard refuses access | Check MagicDNS, tailnet HTTPS, the TCP 443 grant, administrator logins and the signed-in user. Use an untagged device on the gateway’s tailnet. |
| Host online, service unresponsive | Check the selected device ID and port grant. Confirm the app listens on an address reachable over Tailscale. For HTTPS, the certificate must be trusted and match the upstream hostname. |
| Certificate missing or issuance failed | Check public A and AAAA records, inbound TCP 80 and 443 and the last attempt in the certificate dialog. Fix DNS or reachability before retrying. |
| Gateway needs to sign in again | Use the local console to reconnect to the original tailnet. See [key renewal and recovery](../SECURITY.md#keys-and-recovery) before changing files. |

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

Keep the archive encrypted and off the gateway host. After a routine backup, run `docker compose start ts-egress`. For a source upgrade, run `docker compose up -d --build` with the same project and volume. A previously claimed gateway keeps its password and has no setup token.

Restore a **trusted, complete** archive into an empty volume. Keep the original project stopped. Block public traffic at the host until you have reviewed the restore. Choose a new project name and use it for every later Compose command. The following assumes the supplied named volume and the same source checkout. Review the restored administrators, routes and blocks before allowing public traffic.

```sh
archive=backup/your-verified-backup.tgz
docker compose stop ts-egress &&
  export COMPOSE_PROJECT_NAME=ts-egress-restored &&
  docker compose run --rm --no-deps -T --entrypoint sh ts-egress \
    -ec 'entries=$(ls -A /data) && test -z "$entries" && tar -C /data -xzf -' < "$archive" &&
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

Run `./ts-egress -state-dir ./data` with a dedicated unprivileged account and permission to bind ports 80 and 443. The setup listener defaults to `127.0.0.1:8080`. Read `./data/setup-token` on first run. Use `./ts-egress -help` for listener options. For password recovery, stop the process and run `./ts-egress -state-dir ./data -recover-admin`.
