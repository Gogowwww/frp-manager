# FRP Manager

A self-hosted web UI and dashboard for [frp](https://github.com/fatedier/frp): run **frps** and **frpc** from your browser instead of editing TOML files, restarting systemd units and reading logs over SSH.

[![License](https://img.shields.io/github/license/Gogowwww/frp-manager)](LICENSE)
[![Release](https://img.shields.io/github/v/release/Gogowwww/frp-manager)](https://github.com/Gogowwww/frp-manager/releases)
![Platform](https://img.shields.io/badge/platform-Linux-blue)
[![Docker](https://img.shields.io/badge/image-ghcr.io-2496ED?logo=docker&logoColor=white)](https://github.com/users/Gogowwww/packages/container/package/frp-manager)
[![Website](https://img.shields.io/badge/website-frp--manager.org-0e9f6e)](https://frp-manager.org)
[![Plumber Score](https://score.getplumber.io/github.com/Gogowwww/frp-manager.svg)](https://score.getplumber.io/github.com/Gogowwww/frp-manager)

**English** · [Français](README.fr.md) · [简体中文](README.zh.md)

![FRP Manager dashboard](.github/img/dashboard-en.png)

## Quick start

**With apt** — once FRP Manager's repository is added: `sudo apt install frp-manager`, then `apt upgrade` for updates; see [Install with apt](https://frp-manager.org/docs/installation/#install-with-apt).

**With Docker Compose** — the image contains frps and frpc, and the panel runs them itself (standalone mode, nothing to install on the machine):

```bash
curl -O https://raw.githubusercontent.com/Gogowwww/frp-manager/main/docker-compose.yml
docker compose up -d
```

The panel listens on all interfaces (`0.0.0.0:8765`): browse to `https://<server-address>:8765` and create the administrator account right away. To keep it reachable from the machine only, set `bind_host` to `127.0.0.1` (or `FRP_MANAGER_HOST=127.0.0.1` with Docker); see [Reaching the panel from another machine](https://frp-manager.org/docs/installation/#reaching-the-panel-from-another-machine).

**Manual install** — on a machine without apt or Docker, the install script downloads the binary for this architecture and sets up the panel (a single program, no dependency), frp and their systemd services:

```bash
curl -fsSLO https://github.com/Gogowwww/frp-manager/releases/latest/download/install.sh
sudo bash install.sh
```

Existing installs made from the old archive can update from the panel while the first zip-free release is the latest (it carries a one-time transition archive), or run this command once; the configuration is kept. Not ready to install? The [live demo](https://frp-manager.org/demo/) runs the real interface with sample data.

## Features

- **Dashboard**: automatic detection of frps/frpc systemd services, binaries, configs and Docker containers, or, with Docker, frps and frpc run by the panel itself; start, stop, restart, start on boot; live status over WebSocket, including whether frpc's tunnels are actually established on the server; nicknames; a deleted frps/frpc service can be reinstalled in one click; one or more complete TOML files can become new instances, with a preview of the server and ports and a warning when a tunnel name is already used by another frpc on the same server; each instance's configuration is exported in one click.
- **Ports (frpc)** : readable list (`vps.example.net:25565 → 127.0.0.1:25565`) and a guided editor for `tcp`, `udp`, `http`, `https`, `stcp`, `xtcp` and visitors, with PROXY protocol, encryption and compression options, the same port in TCP and UDP at once, and [port ranges](https://frp-manager.org/docs/installation/#ports-tcp--udp-and-port-ranges) (`30000-30010`). Settings the editor does not handle are kept as they are. A port left without a number gets its public port from the server; the panel can show it, after a confirmation, through frpc's local dashboard (see [SECURITY](.github/SECURITY.md)). A tunnel can be paused without being removed. A port can be moved to another frpc instance, with a firewall/DNS/visitors checklist.
- **Clients (frps)**: who is connected to the server and which ports each client hosts, read from frps's own dashboard — which the panel turns on for you in one click, with a random password, containers included. Each client's round-trip latency and TCP retransmission rate are shown next to its address.
- **Firewall (frps)**: allow-only or block rules by address, network or whole provider (AS number), applied in the kernel with nftables before Docker's NAT; blocked connections in real time; optional community lists.
- **Configuration**: frpc settings in sections, each field showing its TOML key; configs are parsed before being written.
- **Logs**: systemd journal, log file, output of the frps/frpc run by the panel, or Docker container, streamed live (WebSocket, SSE fallback), with a filter.
- **Notifications**: webhooks to Discord, Slack, Telegram, ntfy, Gotify or any URL (JSON template, HMAC signature) for stopped instances, offline tunnels, locked-out addresses and updates.
- **Updates**: one-click frp install with SHA-256 verification, manual archive upload verified against the published or pinned SHA-256, one-click panel update.
- **Users and permissions**: several accounts, each with a role (administrator, operator, viewer) or a custom set of permissions, optionally limited to some instances; changes apply at once, open sessions included. Each account sets its own display name and sees its open sessions, to revoke one or sign out all the others.
- **Single sign-on**: OpenID Connect (Keycloak, Authentik, Authelia, Zitadel, Google, Microsoft Entra…), with accounts prepared by email or created on first sign-in, and roles taken from the provider's groups.
- **Passkeys**: sign in without a password, with your phone, computer or security key (fingerprint, face, PIN); several passkeys per account.
- **Interface**: light and dark themes, desktop and mobile, in English, French and Simplified Chinese (picked from your browser, changeable in Settings).

| Ports | Port editor |
|:---:|:---:|
| ![Ports](.github/img/ports-en.png) | ![Port editor](.github/img/port-editor-en.png) |
| **Live logs** | **Settings** |
| ![Live logs](.github/img/logs-en.png) | ![Settings](.github/img/settings-en.png) |

The screenshots are checked against the latest release: CI fails when one is
older than the release (`.github/workflows/readme-shots.yml`). Maintainers can
run the check locally with `node .github/scripts/check-readme-shots.cjs`.

## Why this panel

frp is a single binary configured by TOML files. Running it by hand works well, but day-to-day management stays manual: editing a file over SSH for every new port, restarting the right unit, checking which port is already taken, finding the right log. FRP Manager keeps that model and adds a layer on top of it:

| Task | Manual frp | FRP Manager |
|---|---|---|
| Add or change a tunnel | edit `frpc.toml`, restart frpc | guided form, TOML validated before saving, save and apply in one click (hot reload when frp allows it) |
| See what is exposed | read the configs | list of ports with their path, per client |
| Several frps/frpc instances | one unit and one file per instance to track | detected automatically, one card each; a new one is created from the dashboard with free ports |
| Filter who reaches frps ports | write nftables or iptables rules | rules by IP, network or AS, tested before applying |
| Follow logs | `journalctl -fu frpc` over SSH | live logs in the browser |
| Update frp | download, check, replace the binaries, restart | one click, SHA-256 checked, services restarted |

The panel does not replace frp nor change its configuration format: files stay plain TOML that you can still edit by hand, and removing the panel leaves frp running as before.

## Security

The panel controls exposed ports and runs as root, so it is locked down by default:

- **Mandatory initial setup**: no page or API route answers until an administrator account exists (password of 12 characters or more).
- **Password hashing** with argon2id; older hashes (scrypt, SHA-256) are accepted once and rehashed automatically.
- **Listens on all interfaces (`0.0.0.0`)** in a new install; to keep it reachable from the machine only, set `bind_host` to `127.0.0.1` (or `FRP_MANAGER_HOST`).
- **Brute-force protection**: attempts limited per IP, with a growing lockout.
- **Least privilege**: every API route and WebSocket checks the account's permissions; an account that manages users can't grant more than it has, and only a full administrator configures single sign-on.
- **Passkeys (WebAuthn)**: added only after confirming the password, user verification required, passkeys tied to the panel's domain, signature counter checked.
- **OpenID Connect**: authorization code flow with PKCE, `state` and `nonce`; the ID token's issuer, audience and expiry are checked; accounts are linked by provider and subject, or by an email the provider has verified.
- **Web hardening**: CSRF token on every change, HttpOnly / SameSite=Lax / Secure cookies, Content-Security-Policy, X-Frame-Options, Referrer-Policy.
- **System hardening**: no shell commands built from user input, allow-listed service and container names, configs confined to frp's directories, safe archive extraction.
- **Supply chain**: frp archives (downloaded or uploaded by hand) checked against their published or pinned SHA-256; panel updates checked against their published SHA-256 and a detached Ed25519 signature over the checksums, whose public key is embedded in the binary; third-party mirrors (ghproxy, ghfast, gh-proxy) can be disabled, and when github.com is unreachable they are only used with a checksum from github.com or pinned in the panel — never one served by the mirror itself.

> **Docker warning**: the standalone mode (`docker-compose.yml`) only adds the `NET_ADMIN` capability, for the firewall: whoever controls the panel can change the machine's network rules. Nothing of the host is mounted, and there is no `privileged` mode or Docker socket. Read [the Docker section of the installation guide](https://frp-manager.org/docs/installation/#docker-and-portainer) before deploying it.

Threat model and vulnerability reporting: [SECURITY.md](.github/SECURITY.md).

## Documentation

- [Website](https://frp-manager.org): overview, live demo and the full documentation
- [Installation, configuration and uninstall](https://frp-manager.org/docs/installation/): requirements, Docker images and their privileges, versions and pre-releases, configuration keys, port ranges and TCP + UDP, reverse proxy, lost password, file structure
- [Security policy](.github/SECURITY.md)
- [Changelog](https://frp-manager.org/docs/changelog/)

## Contributing

Bug reports, ideas, translations and pull requests are welcome: see [CONTRIBUTING.md](.github/CONTRIBUTING.md) and the [code of conduct](.github/CODE_OF_CONDUCT.md). Addresses worth blocking can be shared through the firewall's **Publish** button or on the [`blocklists`](https://github.com/Gogowwww/frp-manager/tree/blocklists) branch.

## License

[Apache 2.0](LICENSE).

## Acknowledgements

[fatedier/frp](https://github.com/fatedier/frp), the project this panel is built around.

## Development

New versions ship as pre-releases first, to be tested before being promoted to a release.

[![Star History Chart](https://api.star-history.com/chart?repos=Gogowwww/frp-manager&type=date&legend=bottom-right)](https://www.star-history.com/?repos=Gogowwww%2Ffrp-manager&type=date&legend=bottom-right)
