# ts-egress

ts-egress is a reverse proxy for Tailscale. One Docker container gives your web apps public HTTPS addresses and keeps the admin dashboard on your tailnet.

[Quick start](#quick-start) · [Access](docs/operations.md#tailnet-access-policy) · [Upgrades](#before-upgrading-from-v023) · [Security](SECURITY.md)

<picture>
  <source media="(max-width: 640px)" srcset="docs/images/services-mobile.png">
  <img src="docs/images/services.png" alt="The Services dashboard lists public domains, Tailscale hosts, service responses, certificates and traffic. The preview route is disabled." width="1120">
</picture>

*The Services dashboard with sample traffic.*

## How it works

Your notes app runs on port `8080` at home. Point `notes.example.com` at a public server running ts-egress. The container joins your tailnet as its own device, gets a Let’s Encrypt certificate and forwards requests to the app. You don’t need to forward ports on your home router.

<picture>
  <source media="(max-width: 640px)" srcset="docs/images/request-mobile.svg">
  <img src="docs/images/request.svg" alt="A browser connects to notes.example.com over HTTPS on port 443. The gateway checks Basic authentication and forwards the request over Tailscale to the notes device on port 8080." width="880">
</picture>

**Visitors do not need Tailscale.** Anyone can reach a published service. Protect private content with the app’s own login or per-service Basic authentication. Give the gateway access only to the backend ports it needs.

The gateway accepts traffic directly on your public IP. You supply the bandwidth and any DDoS protection. It supports HTTP and HTTPS backends, streaming and WebSockets.

## Quick start

These steps build from source. The dashboard adds `+source` to the version. For a prebuilt container, use the `compose.yaml` attachment from the [matching release](https://github.com/wanderson9/ts-egress/releases) when available. It pins the image by digest. [Linux binaries](docs/operations.md#standalone-binary) are also available.

**The v0.2.3 image predates device checks and the setup-token file.** [Read the migration steps](#before-upgrading-from-v023) before upgrading an existing gateway.

### 1. Start the gateway

Use a host with [Docker Engine 28 or later](https://docs.docker.com/engine/network/port-publishing/), Docker Compose and a domain you control. Enable MagicDNS and [HTTPS certificates](https://tailscale.com/docs/how-to/set-up-https-certificates) on your tailnet.

```sh
git clone https://github.com/wanderson9/ts-egress.git
cd ts-egress
docker compose up -d --build
docker compose exec ts-egress cat /data/setup-token
```

Keep the setup port on loopback. For a remote host, run this on your computer.

```sh
ssh -N -L 127.0.0.1:8080:127.0.0.1:8080 user@host
```

### 2. Join your tailnet

1. Open [the local console](http://127.0.0.1:8080), enter the setup token and create a unique local password. The token rotates on each unclaimed start and disappears after setup.
2. Choose a device name you can disclose in public certificate logs. Enter the Tailscale administrator logins and certificate contact email. Review and accept the terms.
3. Sign in to the intended tailnet. If your network requires device approval, approve the gateway in Tailscale. A tagged gateway needs an explicit administrator login.
4. Keep the gateway unshared. [Restrict dashboard access](docs/operations.md#tailnet-access-policy) to your administrators on tailnet TCP `443`. Open the private dashboard on an authorized, untagged device. If you used SSH, you can copy the dashboard URL to that device. Sign out of the local console when you're done.

### 3. Publish the notes app

Point your domain’s A record at the gateway. Add an AAAA record only if IPv6 works. Allow public TCP `80` and `443`. **Keep the gateway’s setup port `8080` private.**

In **Services**, choose **Add service**. Replace these example values with your own.

| Field | Example |
| --- | --- |
| Domain | `notes.example.com` |
| Host | `notes.example.ts.net` |
| Port and protocol | `8080` over HTTP |
| Basic authentication | Enabled for `reader` with a unique password |

<details>
<summary>View the service editor</summary>

<img src="docs/images/add-service.png" alt="Add service form with the notes domain and device selected, Basic authentication checked and password still empty." width="500">

</details>

Gateway Basic authentication consumes the `Authorization` header. If your app needs that header for its own login or API tokens, use the app’s authentication instead.

Choose **Add service**, then **Save changes**. Review access before confirming. Visit your HTTPS address from outside the tailnet. Check the certificate, confirm the browser asks for credentials and sign in to verify the app.

## Service status

**Enabled** describes the route setting. The dashboard checks the Tailscale host, the app’s response to `HEAD /` and the cached certificate separately. Even a `401` or `405` confirms a response. Only an outside request tests the whole path.

Expand a domain to see up to 24 hours of client activity. Restarting clears the counters. Address blocks apply to new requests across all services. Check the entire address range before confirming.

<picture>
  <source media="(max-width: 640px)" srcset="docs/images/clients-mobile.png">
  <img src="docs/images/clients.png" alt="Expanded notes service showing three example client addresses, requests, bytes transferred, errors, last activity and block controls." width="1120">
</picture>

## Device changes

The gateway remembers the selected device ID. Renewing a node key keeps the route if the ID and configured name or IP stay the same. If you rename a backend, update routes that use its old name. A replacement device that reuses the address stays blocked.

<picture>
  <source media="(max-width: 640px)" srcset="docs/images/device-mobile.svg">
  <img src="docs/images/device.svg" alt="The saved route points to device A. Renewing its key keeps the selection. A replacement device B with the same name stays blocked until an administrator selects and saves it." width="880">
</picture>

Keep `/data` private. It holds the gateway identity, certificate keys, password verifiers and routes. [Stop the gateway before making a backup](docs/operations.md#backup-and-recovery). Never run two copies of the same identity. See [key rotation and recovery](SECURITY.md#keys-and-recovery).

## Before upgrading from v0.2.3

**Plan for downtime.** Older routes have no saved device ID and stay blocked even when marked enabled. Treat old logs as sensitive. The `v0.2.3` image printed its setup token there.

1. Verify the current tailnet, remove any gateway shares and review administrator access. The first connection after upgrade records the tailnet ID.
2. Close public ports, stop the gateway and [back up the complete volume](docs/operations.md#backup-and-recovery). Upgrade using the same volume.
3. In **Services**, edit each route. Verify the device against Tailscale’s device list, select it again and save. Shared devices are ineligible.
4. Check authentication for every enabled domain before reopening public ports. Test each one from an outside network.

[Operations guide](docs/operations.md) · [Changelog](CHANGELOG.md) · [Contributing](CONTRIBUTING.md) · [Report a vulnerability privately](SECURITY.md#report-a-vulnerability) · [MIT license](LICENSE)
