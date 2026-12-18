# Security policy

FRP Manager drives network services exposed to the Internet (frps, frpc),
firewall rules and, depending on the installation, the host system with root
privileges. A flaw in the panel can therefore have serious consequences:
please report it responsibly.

## Reporting a vulnerability

- **Do not open a public issue.**
- Use GitHub's private reporting: the repository's **Security** tab, **Report a
  vulnerability** button
  ([direct link](https://github.com/Gogowwww/frp-manager/security/advisories/new)).
- Include the panel version (at the top of the sidebar), the install method
  (script or Docker), the steps to reproduce and the impact you have in mind.

This project is maintained on a volunteer basis: expect an acknowledgement
within 7 days and, for a confirmed flaw, a fix released as a pre-release as
soon as possible. The report is credited in the release notes if you wish.

## Supported versions

| Version | Security fixes |
|---|---|
| Latest release (`:latest`) | yes |
| Latest pre-release (`:dev`) | yes |
| Older versions | no: please update |

## Threat model (summary)

**What the panel protects**

- Access to the interface and the API: username and password required (initial
  setup enforced on first launch, unlocked by a setup token printed in the
  journal), password hashed with argon2id (at most two
  hashes computed at once), login attempts limited per IP, HttpOnly / SameSite=Lax / Secure
  (over HTTPS) sessions, CSRF token on every request that changes something.
- The administrator's browser: strict Content-Security-Policy for scripts
  (nonce), X-Frame-Options, data escaped everywhere (values inserted in the
  server's pages, DOM built without `innerHTML`).
- The system: no command passed to a shell with user input, service and
  container names allow-listed, configurations validated (TOML parsed) and
  confined to frp's configuration directories, archives extracted without
  `extractall` (paths, links and size checked). Log files read by the panel
  (including a custom `log.to`) are confined to the frp log directory, after
  resolving symlinks.
- The supply chain: frp archives (downloaded or uploaded by hand) checked
  against the SHA-256 published with each fatedier/frp release or pinned in
  Settings; third-party mirrors (ghproxy, ghfast, gh-proxy)
  can be disabled and are never used without a trusted checksum — obtained
  from github.com or pinned in Settings, never served by the mirror itself;
  the panel update checksums are checked against their detached Ed25519
  signature, then the binary against its SHA-256, with the public key embedded
  in the binary.

**What the panel does not protect**

- **An authenticated administrator has, by design, root-equivalent power over
  the machine**: they install binaries, write systemd units, change the
  firewall. Protecting the password means protecting the machine.
- **With Docker (`docker-compose.yml`, standalone mode)**, frps and frpc run
  inside the container: nothing of the host is mounted, no `privileged`, no
  `pid: host`, no Docker socket (see
  [installation.md](https://frp-manager.org/docs/installation/#docker-and-portainer)).
  The only extra privilege is `NET_ADMIN`, for the firewall: on the host
  network, whoever controls the panel can change the machine's network and
  firewall rules. Without `NET_ADMIN`, the container can change nothing of the
  machine's network.
- The generated HTTPS certificate is self-signed: it encrypts, but does not
  authenticate the server. For access from the Internet, put the panel behind
  a reverse proxy with a valid certificate, or only reach it through a VPN or
  an SSH tunnel.
- Behind a reverse proxy, the panel sees the proxy's address unless the proxy is
  listed in Settings → HTTPS and reverse proxy (`trusted_proxies`): only from a
  listed address or network are `X-Forwarded-For` and `X-Forwarded-Proto`
  honoured. Until it is, login rate limiting, audit logs and firewall verdicts
  refer to the proxy: filter access at that level too.
- HSTS is off by default. Turned on, it tells the browser to refuse HTTP for
  that name for a year: only enable it with a valid certificate, and remember
  that going back to plain HTTP will make the panel unreachable until the
  browser's entry expires (or is cleared).
- frp tokens are stored in plain text in the TOML files, as frp requires; the
  configuration editor shows them to administrators. New installs generate a
  random token and write the frp configs as root-only (0600).
- **The kernel**: the panel disables MPTCP on its listener and for frps/frpc
  (CVE-2026-98432), but that is only defense in depth. A kernel with the fix
  (5.10.272, 5.15.223, 6.1.190, 6.6.159, 6.12.113, 6.18.56, 7.2.10, 7.3 or
  later) is still required.
- **Port assigned by the server**: frpc only gives it through its local
  dashboard (its web API). The "Show the assigned port" button on the Ports
  page turns it on in `frpc.toml`, after a confirmation: it listens on
  `127.0.0.1` only, on a free port from 7400, with the `frp-manager` user and
  a random password, in plain text in the file like the token. Anyone with
  local access to the machine and this password can drive frpc through this
  API (reload, read or change its configuration). Nothing is turned on
  without that click; to avoid it, give the port a number. To remove it:
  Settings → frpc configuration, "Local dashboard".
- **Permissions marked "sensitive" amount to root on the machine**: editing an
  frp configuration (frpc plugins can expose local files), the firewall, frp
  installation, the panel update, settings, accounts. Only grant them to people
  you would give root access to. An account limited to some instances keeps
  only instance permissions, but `config.write` on one instance remains
  sensitive.
- **Single sign-on trusts the identity provider**: whoever controls its
  accounts or groups controls who signs in (and with which role, if roles follow
  the groups). The ID token is received straight from the provider's token
  endpoint over HTTPS; its signature is also checked against the provider's
  JWKS (asymmetric algorithms only), then its issuer, audience, expiry and
  nonce. Accounts are linked by email only when the provider marks the email as
  verified.
- **Passkeys (WebAuthn)**: adding one requires the account password; signing
  in requires user verification by the device (biometrics or PIN). The panel
  checks the challenge (single use, 5 minutes), the origin, the domain the
  passkey was created on, the signature (ES256, EdDSA, RS256) and the signature
  counter when the authenticator keeps one. The authenticator model is not
  checked (attestation "none"). Failed passkey sign-ins count towards the
  per-IP lockout, like passwords.

**Recommendations**

1. A new install listens on `0.0.0.0`. Set `bind_host` to `127.0.0.1` (or
   `FRP_MANAGER_HOST=127.0.0.1` with Docker) to keep it on the machine, and
   reach it through an SSH tunnel, a VPN or a reverse proxy.
2. If it stays open to the network, create the account right away with the
   setup token shown by `journalctl -u frp-manager`, and filter access by IP.
3. Use a long, unique password, and a long, unique frp token per server.
4. Disable third-party mirrors (Settings → Panel access) if github.com is
   reachable for you.

## Anonymous statistics

The panel sends nothing to the project unless its administrator turns on
**anonymous statistics** (off by default; initial setup or Settings → Panel
access). Then, once a day, it sends only its version, architecture and install
method to `https://frp-manager.org/api/ping`: no identifier, no address,
no frp configuration. The website keeps daily counters only and does not store
IP addresses. Details:
[installation guide](https://frp-manager.org/docs/installation/#anonymous-statistics).

## Database

The panel uses no SQL database: its configuration is a JSON file
(`/etc/frp-manager/frp-manager.json`, readable by root only) and its state
another one (`/var/lib/frp-manager/state.json`). There is therefore no SQL
injection surface.
