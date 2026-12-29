# Changelog

## v0.3.0 (unreleased)

**Existing gateways need a migration window.** [Back up the stopped volume](docs/operations.md#backup-and-recovery) and [verify every backend](README.md#before-upgrading-from-v023) before restoring public access.

### Access and routing

- The gateway records its tailnet ID. Dashboard access checks Tailscale identity and network membership. Shared and tagged devices cannot act as human administrators.
- A service saves the selected device ID. Another device cannot inherit the route by reusing its hostname or address. Older routes stay blocked until an administrator chooses the device again.
- The proxy strips untrusted identity headers, rejects forward-proxy requests and closes streams when a route changes target, loses access or turns off.
- Public listeners limit open sockets before TLS and request parsing. Service limits include authentication work. Stalled uploads and HTTP/1 response cleanup have idle deadlines.

### Setup and storage

- Read the initial setup token from `/data/setup-token`. It no longer appears in container logs. Manage services through the private dashboard.
- State directories have a single writer. Keep one private volume per gateway. The container runs as UID 10001 without Linux capabilities.
- Offline recovery can replace the administrator list. [Key recovery instructions](SECURITY.md#keys-and-recovery) cover lost devices, exposed state and certificate replacement.
- The console distinguishes device approval, missing administrators and sign-in to the wrong tailnet. It keeps local sign-out available when you open the private dashboard.
- A [storage warning](SECURITY.md#storage-warnings) identifies changes that took effect but might not survive a restart. Invalid recovery options fail before the gateway starts.
- The [backup helper](docs/operations.md#backup-and-recovery) checks the stopped volume and writes a manifest alongside the archive. Keep both files for restore.
- Release downloads include a Compose file pinned to the verified image digest. The repository template still uses the version tag.

### Dashboard

- The service list distinguishes route settings, device connectivity, HTTP responses and certificate status.
- Changes to public access require review. Saving an old draft cannot silently replace a newer configuration.
- Client controls show address range blocks. Turning off country lookup cancels outstanding requests and clears cached results.
- IP blocks and changes to public HTTPS require confirmation against current settings. The dashboard clears privileged views when it receives an access denial.
- Gateway Basic authentication consumes the `Authorization` header. The service editor warns when an app would lose its own credentials.

## v0.2.3

See the [release notes and downloads](https://github.com/wanderson9/ts-egress/releases/tag/v0.2.3) and [setup instructions for that version](https://github.com/wanderson9/ts-egress/blob/v0.2.3/README.md).
