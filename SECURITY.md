# Security policy

## Report a vulnerability

Use [GitHub private vulnerability reporting](https://github.com/wanderson9/ts-egress/security/advisories/new) for access-control failures, unintended public exposure, credential leaks or other security problems. Keep details out of public issues and pull requests. If private reporting is unavailable, request a private contact without describing the flaw.

Include the version or commit, deployment method, expected boundary, minimal reproduction with fictional identities, and observed impact. Remove credentials, login URLs, addresses, cookies, personal information and real domains. Never attach a data volume or raw logs.

Security fixes target the latest release. Source changes may be unreleased. Check the [upgrade notes](README.md#before-upgrading-from-v023) against the image or binary you run.

## Trust boundaries

| Boundary | What to rely on | What to protect |
| --- | --- | --- |
| Public TCP 80 and 443 | Exact configured domains, HTTP redirects and ACME challenges, TLS and optional per-service Basic authentication | Every enabled public service accepts visitors outside Tailscale. Protect backend accounts, private paths and state-changing actions. |
| Dashboard on tailnet TCP 443 | Current Tailscale identity, network membership, an untagged user device and administrator policy | Limit inbound grants to trusted users. Every admitted administrator can publish reachable services, change access and sign out the gateway. |
| Local console | Host loopback publishing, the first-run token, then a local password and expiring session | Trust the host, browser, SSH forwarding path and Docker network. Local HTTP cookies can be sent to other applications on the same hostname. |
| Backend connections | Eligible peer in the enrolled network, saved device ID, address and socket checks | Bind backend ports to the intended service. A different process on the same device and port retains that route. Prefer verified HTTPS where possible. |
| Persistent volume | One writer, private files and atomic replacement of application settings | Host administrators, the Docker daemon and anyone who can read or replace the volume are trusted. File permissions do not encrypt keys. |

The dashboard derives identity from the connection through Tailscale WhoIs and checks the current network map. A shared device, a tagged device or a forwarded identity header cannot act as a human administrator. Do not [share the gateway](https://tailscale.com/docs/features/sharing) or forward requests to the dashboard from a trusted device. Keep open access off. Login names entered manually bind to a user ID on first verified access. Verify the account and restrict the tailnet policy **before** granting access.

The gateway trusts Tailscale's control plane, local network map and device keys. Policy and membership changes take time to reach nodes. New connections check the selected device and configured name or IP before and after dialing. The gateway rechecks established connections on a ten-second poll and closes them on logout. A stale network map can delay revocation. For immediate isolation, stop the gateway or block public traffic at the host.

Backends receive a rewritten client address from the direct connection. The gateway strips common forwarded identity headers. Do not treat arbitrary request headers or the gateway's Tailscale source IP as proof of a visitor's identity. A trusted proxy in front of the gateway also changes what IP blocking and rate limits can see.

## Keys and recovery

- **Setup token and local password.** The unclaimed token lives in `setup-token` and rotates on restart. Restart an unclaimed gateway if the token is disclosed. After claim, use the [password page](http://127.0.0.1:8080/password) or [offline recovery](docs/operations.md#backup-and-recovery). A new login, password change, local sign-out or restart invalidates earlier local sessions. A session lasts at most eight hours.
- **Enrollment credentials.** Interactive sign-in needs no reusable [auth key](https://tailscale.com/docs/features/access-control/auth-keys). The embedded client can read `TS_AUTHKEY`, `TS_AUTH_KEY`, OAuth or identity-provider credentials, and `TS_CONTROL_URL` from the process environment. Do not leave enrollment secrets in Compose, images, shell history or logs. If one leaks, revoke it and remove unauthorized machines separately. Revoking the enrollment key alone leaves enrolled nodes authorized.
- **Gateway identity.** Keep `tailscale/` private and persistent. On [node key expiry](https://tailscale.com/docs/features/access-control/key-expiry), sign in from the local console to the original tailnet. Check the device and expiry in Tailscale. A restart normally reuses the node. Signing out interrupts service. Use a new empty volume for a different tailnet.
- **Wrong network or stolen node state.** Stop the gateway and remove the affected machine in the Tailscale admin console. Secure the host, remove any stale enrollment credentials and make an encrypted backup. With the gateway stopped, move only `tailscale/` out of the active state directory to protected quarantine. Restart, sign in to the original tailnet and check the replacement device's tags and grants. Preserve the tailnet ID and administrator bindings. If the whole volume was exposed, rotate the other credentials below as well.
- **Backend replacement.** Ordinary node key renewal that preserves the device ID and configured name or IP needs no route edit. A reused name or address with a different ID remains blocked. Verify the new device and service independently, then edit and save the route. Change shared passwords if the previous backend or volume was compromised.
- **Basic authentication.** The local and per-service passwords are separate. `settings.json` and `routes.json` contain bcrypt verifiers. Change a service's password in Edit and save the route. A blank new password keeps the existing verifier for the same domain and username. Turning off Basic authentication removes the gateway's password check.
- **Public TLS.** `certs/` contains the ACME account and domain private keys. Renewal can reuse a domain key. Disabling or removing a route stops new public service requests but does not erase the files or revoke the certificate. Existing automatic renewal work may persist until restart. To force replacement, stop the gateway, back up state and move only the affected `certs/<domain>` and `certs/<domain>+rsa` entries to secure quarantine. Preserve `acme_account+key` unless handling account compromise. Restart, verify public DNS, request the enabled domain and inspect the new certificate externally. Reissuance can cause downtime and is subject to CA limits. Follow [Let's Encrypt revocation guidance](https://letsencrypt.org/docs/revoking/) for exposed keys.

## Storage warnings

If a save fails before file replacement, the previous file remains in place. An opt-out from country lookups still stops lookups immediately. If file replacement succeeds but the gateway cannot confirm the directory write, the new policy takes effect and the console warns that the change may be lost after a restart.

Check the volume and host logs. Review the current policy before retrying the save. If public access is uncertain, block public traffic at the host until you have verified the saved configuration after a restart. Keep the entire state directory together during recovery.

## Privacy and availability

Withdrawing certificate consent blocks new public HTTPS requests across all domains, including those with valid cached certificates. Existing streams can continue. Restoring consent can make enabled services public again. Review the affected domains first.

The gateway contacts Tailscale, configured backends and the ACME provider. The UI can trigger a cached GitHub release check at most hourly. The supplied builds use `ts_omit_logtail`. Administrator logins, connection errors, hostnames or client addresses can appear in local logs. Limit access and retention.

Client activity stays in memory for up to 24 hours. `blocked-ips.json` stores persistent addresses and ranges. Optional country lookup sends eligible public client IPs to ipwho.is when a dashboard user requests lookups. `geo-quota.json` records the preference and request timing. Disabling cancels pending requests and clears the in-memory cache. It cannot retract data already sent. If saving fails, correct the storage error and verify the setting before restarting.

This is a single-instance gateway. Connection limits and idle timeouts cannot protect against volumetric denial of service. Keep a recovery path that works when the gateway's Tailscale node is signed out.
