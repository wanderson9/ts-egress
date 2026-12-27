# Changelog

## v0.3.0 (unreleased)

**Existing gateways need a migration window.** [Back up the stopped volume](docs/operations.md#backup-and-recovery) and [verify every backend](README.md#before-upgrading-from-v023) before restoring public access.

### Access and routing

- The gateway records its tailnet ID. Dashboard access checks Tailscale identity and network membership. Shared and tagged devices cannot act as human administrators.
- A service saves the selected device ID. Another device cannot inherit the route by reusing its hostname or address. Older routes stay blocked until an administrator chooses the device again.
- The proxy strips untrusted identity headers, rejects forward-proxy requests and closes streams when a route changes target, loses access or turns off.

### Setup and storage

- Read the initial setup token from `/data/setup-token`. It no longer appears in container logs. Manage services through the private dashboard.
- State directories have a single writer. Keep one private volume per gateway. The container runs as UID 10001 without Linux capabilities.
- Offline recovery can replace the administrator list. [Key recovery instructions](SECURITY.md#keys-and-recovery) cover lost devices, exposed state and certificate replacement.

### Dashboard

- The service list distinguishes route settings, device connectivity, HTTP responses and certificate status.
- Changes to public access require review. Saving an old draft cannot silently replace a newer configuration.
- Client controls show address range blocks. Turning off country lookup cancels outstanding requests and clears cached results.

## v0.2.3

See the [release notes and downloads](https://github.com/wanderson9/ts-egress/releases/tag/v0.2.3) and [setup instructions for that version](https://github.com/wanderson9/ts-egress/blob/v0.2.3/README.md).
