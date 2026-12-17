---
title: Install the server from the binary
description: Install the BDR server natively on Linux, macOS or Windows with the signed installer — one binary, an embedded panel and a persistent system service.
sidebar:
  order: 2
---

If you would rather not run containers, every release publishes a native
installer per platform. It sets up the same server as the
[Docker stack](/bdr/docs/quick-start/docker/): one `bdr-control` binary with the web panel
embedded, the Kopia helper bundled, and a system service that keeps everything
running across reboots.

## Requirements

- Linux (amd64, arm64 or arm), macOS, or Windows, with root or administrator
  rights.
- Network reachability from the agents.

| Port | Purpose |
|---|---|
| TCP `8080` | Web panel and REST API |
| TCP `8443` | Agent listener (mTLS) |
| TCP `51515` | Kopia Repository Server (optional) |

For production, put TLS in front of the panel: the Compose stack ships Caddy
for that job, while on a native install you terminate TLS with your own reverse
proxy. The checklist is in the [production guide](/bdr/docs/deployment/production/).

## Linux and macOS

Download the installer, review it, and run it — two separate steps:

```bash
curl -fsSL https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh -o install.sh
less install.sh          # always review before running
sudo bash install.sh
```

:::caution[Download to a file, then run]
Do not collapse the steps. `bash <(curl …)` with sudo fails because sudo closes
the extra file descriptors, and `curl … | bash` with sudo masks download errors
behind a confusing `curl: (23)`. Saving the script to a file also gives you the
chance to read it with `less` before you run it.
:::

## Windows

In PowerShell, as administrator:

```powershell
irm https://github.com/juansoler/bdr/releases/latest/download/install-windows.ps1 -OutFile install-windows.ps1
notepad install-windows.ps1
.\install-windows.ps1
```

Download, review the script in the editor, and run it from the same console.

## What the installer does

- Installs the `bdr-control` binary — on Linux the layout lives under
  `/opt/bdr/bin`, owned by the service user so updates can replace the binary
  by renaming files in place.
- Generates the server secrets (Linux and macOS: `/etc/bdr/bdr.env`).
- Initializes the Kopia repository once; the step is idempotent, so re-running
  the installer never recreates or resets the repository.
- Exports `BDR_KOPIA_KIND` and `BDR_KOPIA_REPO_PATH` in the service
  environment, so the control plane always finds its repository.
- Creates and starts a system service: systemd on Linux, launchd on macOS, and
  a Windows service with automatic recovery after failures.

## First sign-in

On Linux and macOS, read the bootstrap token from the server secrets file:

```bash
sudo grep BDR_ADMIN_TOKEN /etc/bdr/bdr.env
```

Open `http://<server>:8080` and sign in with that token — on Windows, with the
admin token generated during installation. Then create a personal account
(TOTP optional) under **Settings → Users**.

## Verify the release (recommended)

```bash
# 1 · Checksums (download the assets with their real names first)
curl -fsSLO https://github.com/juansoler/bdr/releases/latest/download/SHA256SUMS
shasum -a 256 -c SHA256SUMS          # or: sha256sum -c SHA256SUMS

# 2 · The update channel is Ed25519-signed; the public key ships embedded in bdr-control
curl -fsSL -O https://github.com/juansoler/bdr/releases/latest/download/latest.json{,.sig}

# 3 · Build provenance (GitHub attestations)
gh attestation verify bdr-control-linux-amd64.tar.gz -R juansoler/bdr
```

:::tip[Is curl returning 404?]
Release assets of a private repository cannot be downloaded without
authentication. Either use the GitHub CLI
(`gh release download -R juansoler/bdr -p install-linux.sh`) or add a token
header:
`curl -H "Authorization: Bearer $GITHUB_TOKEN" -fsSL <url> -o install.sh`.
:::

## Updates

The server polls the Ed25519-signed release channel and **notifies** you in the
panel: nothing is installed without your confirmation. Agents update themselves
when idle, verifying the SHA-256 of the binary before swapping it in. See
[how updates work](/bdr/docs/deployment/upgrades/).

## Uninstall

The uninstallers stop the service and remove the binaries, and by default keep
the state, the secrets and the Kopia repository. With `--purge` / `-Purge` they
delete everything after a confirmation — backups on external NAS or S3 always
stay out of reach. The per-OS scripts and the equivalent manual commands are in
[deploy/uninstall/README.md](https://github.com/juansoler/bdr/blob/main/deploy/uninstall/README.md).

## What's next

- [Add a machine and run your first backup](/bdr/docs/quick-start/first-backup/) — enroll an agent and protect a real machine.
- [Production deployment](/bdr/docs/deployment/production/) — harden the server before scaling out.
