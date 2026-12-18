---
title: Agent configuration
description: How bdr-agent enrolls and runs — files on the machine, service per platform, verified flags, environment variables and connection recovery.
sidebar:
  order: 2
---

The agent (`bdr-agent`) is installed on every protected machine, outside
Docker. Enrollment uses a **single-use token** generated from the panel
(**Add machine** → *Install agent*): the panel builds a one-liner or a
downloadable installer with the token embedded, the agent generates a key
pair and a CSR, and the server issues its mTLS identity. After enrolling,
the agent publishes heartbeat and inventory and appears in the panel.

## What the agent reports

While connected, the agent publishes:

- **Heartbeat** — version, state, current job and basic metrics (CPU,
  RAM and free disk per mount).
- **Inventory** on interval — disks, firmware / Secure Boot / TPM,
  BitLocker/LUKS status and the rest of the machine profile.
- **Job progress and logs** while a backup or restore runs.

## Files on the machine

| File | Purpose |
|---|---|
| `agent.json` | Configuration: server URL, agent URL, agent ID, API key, heartbeat interval. |
| `agent.key` / `agent.crt` / `ca.crt` | mTLS identity: private key, client certificate and CA. |
| `agent.log` | Agent log, written by the Windows service and by launchd. |

| Platform | Data directory (default) | Binary directory | Service |
|---|---|---|---|
| Windows | `C:\ProgramData\BDR` | `C:\Program Files\BDR` | SCM service `bdr-agent`, automatic startup with automatic recovery |
| Linux | `/var/lib/bdr-agent` | `/opt/bdr/bin` | systemd unit `bdr-agent.service` |
| macOS | `/Library/Application Support/BDR` | `/opt/bdr/bin` | launchd LaunchDaemon |

The Linux and macOS installers accept `BDR_DATA_DIR` to override the data
directory. On Windows the service log is `C:\ProgramData\BDR\agent.log`
(`<data-dir>\agent.log`); on macOS launchd redirects the daemon output to
`agent.log` inside the data directory.

## Commands and flags

`bdr-agent register` (alias `enroll`) — enrollment:

| Flag | Description |
|---|---|
| `--server URL` | Control plane URL (`http://` or `https://`). Required. |
| `--token TOKEN` | Single-use enrollment token. Required; also accepted through `BDR_ENROLL_TOKEN` so it does not appear in `ps`. |
| `--server-fingerprint sha256:<hex>` | SHA-256 fingerprint of the CA presented during enrollment over HTTPS; ignored on plain `http://`. |
| `--data-dir DIR` | Agent data directory (default `./data/agent`; the installers pass the per-OS path). |
| `--hostname NAME` | Hostname to report (defaults to the system one). |

`bdr-agent run` — service loop:

| Flag | Description |
|---|---|
| `--data-dir DIR` | Agent data directory. |
| `--interval DURATION` | Heartbeat interval; defaults to the value announced by the server (minimum 5 s). |
| `--inventory-interval DURATION` | Inventory refresh interval (default 6 h). |
| `--job-interval DURATION` | Job lease poll interval (default 15 s). |
| `--kopia-binary PATH` | Kopia binary used by the backup jobs (default `kopia`). |
| `--kopia-config FILE` | Legacy Kopia configuration file. |
| `--log-level LEVEL` | `debug`, `info`, `warn` or `error` (default `info`). |
| `--no-selfupdate` | Disables the agent's self-update. Also enabled with `BDR_NO_SELFUPDATE=1`; used by package-managed installs (chocolatey, brew, deb) so the package manager stays the source of truth for the version. |
| `--once` | Run one cycle (heartbeat, inventory and job if any) and exit. |

Maintenance and advanced subcommands:

| Command | Purpose |
|---|---|
| `bdr-agent renew-cert` | Renews the mTLS certificate on demand (new CSR signed by the server). |
| `bdr-agent status` | Prints the agent view returned by the control plane (JSON). |
| `bdr-agent image-fetch` | Restores a staging snapshot from S3 to prepare a bare-metal write. |
| `bdr-agent image-write` | Writes an image to a disk (live environment; requires `--yes`). |
| `bdr-agent rescue` | Interactive bare-metal rescue wizard (rescue ISO): `--server`, `--code`, `--disk-map`, `--netbird-key`, `--ntp-server`, `--yes`, `--no-verify`, `--insecure-tls`. |
| `bdr-agent version` | Prints the agent version. |

`screenhelper` and `service-restart` are internal helpers launched by the
service itself (Windows screen sessions and self-update restarts); do not
run them manually.

## Environment variables

| Variable | Purpose |
|---|---|
| `BDR_FORCE_REENROLL=1` | Skips the installer's duplicate guard and enrolls as a new machine without asking. |
| `BDR_ENROLL_TOKEN` | Alternative way to pass the enrollment token to `register` (used by the installers). |
| `BDR_NO_SELFUPDATE` | Set to `1`/`true`/`yes` to disable self-update (equivalent to `--no-selfupdate`); the Chocolatey service and the Homebrew `service` block set it. |
| `BDR_DATA_DIR` | Overrides the data directory in the Linux/macOS installers. |
| `BDR_SQL_STAGING` | SQL Server: staging folder for `.bak` files (default: the instance `BackupDirectory`). |
| `BDR_PG_PASSWORD` | PostgreSQL: password for `pg_dump`/`pg_restore` and inventory. |
| `BDR_PG_STAGING` | PostgreSQL: dump folder (default: agent temp). |

## Re-enrollment and reconnect

:::caution
Installers are single-use and **not re-runnable** by default: if the
machine already has an `agent.json`, the installer asks in an interactive
terminal whether to forget the previous server and enroll again (which
deletes `agent.json` and the mTLS identity). Without a terminal it aborts
to avoid creating a duplicate machine. To deliberately create a new one,
set `BDR_FORCE_REENROLL=1` and run the installer again.
:::

To relink an existing disconnected machine without deleting anything, use
the **Reconnect** action on its card in the panel: it generates a token
that re-links the agent keeping its identity, groups, plans and history.
This is the typical fix when the agent endpoint stopped resolving (DNS)
or the server moved to a different address.

## Connection self-recovery

The agent also recovers endpoint drift on its own. After **5 consecutive
failed heartbeats** against its configured endpoint, it retries the
heartbeat against its enrollment URL (the main control port, where the API
key alone is accepted) and adopts the current `--agent-url` announced by
the server, persisting it. A 5-minute cooldown prevents hammering the
fallback. The server may also announce a new agent URL in any successful
heartbeat — for example after moving from LAN to NetBird — and the agent
switches automatically. If the recovery reports that the server still
announces the same unreachable endpoint, check the DNS or the server's
`--agent-url`.

## Kopia on the machine

The executor covers file backups, full image captures, Proxmox VM and
LXC jobs, VMware jobs and the SQL Server / PostgreSQL database jobs —
all of them driven by the control plane. Backup jobs run Kopia through
`--kopia-binary`. In native installs the
service units pass the absolute path `/opt/bdr/bin/kopia` because systemd
and launchd do not include `/opt/bdr/bin` in the service PATH. The native
server installer initializes the Kopia repository once (idempotent) and
exports `BDR_KOPIA_KIND` and `BDR_KOPIA_REPO_PATH`; in the Compose stack
the same variables come from `.env`.

:::tip
With NetBird, the first "NetBird IP" printed by
`netbird status --detail` belongs to the management server, not to your
machine. Read your own identity from `netbird status` (the `FQDN:` and
`NetBird IP:` lines). For the server's `--public-url`, use your own
NetBird FQDN (`<host>.netbird.cloud`): the mesh DNS resolves it and it is
stable.
:::

## Install with Chocolatey or Homebrew

For single machines you can skip the one-liner installer and use a package
manager. The binary is downloaded from the matching GitHub release and verified
against its published SHA-256; the agent's self-update stays **disabled**
(`BDR_NO_SELFUPDATE=1`), so versions move only through the package manager
(`choco upgrade` / `brew upgrade`).

Windows (Chocolatey), install and enroll in one step:

```powershell
choco install bdr-agent --params "'/Server:http://bdr.example:8080 /Token:<TOKEN>'"
```

The package uses the same layout as the panel installer
(`C:\Program Files\BDR`, data in `C:\ProgramData\BDR`) and leaves the SCM
service `bdr-agent` running with automatic recovery. Without `/Server` and
`/Token` it installs the binary only and prints the enrollment instructions.

macOS / Linux (Homebrew tap):

```bash
brew install juansoler/bdr/bdrctl     # CLI for the control plane
brew install juansoler/bdr/bdr-agent  # agent
bdr-agent register --server http://bdr.example:8080 --token <TOKEN> --data-dir "$(brew --prefix)/var/bdr"
brew services start juansoler/bdr/bdr-agent
```

:::caution
Enrollment creates a machine in the panel: re-running it (or reinstalling the
Chocolatey package on an enrolled machine, unless you set
`BDR_FORCE_REENROLL=1`) keeps the existing identity. To move a machine to a
different server use the panel's **Reconnect** action instead.
:::

## Updates

Agents update themselves when idle. The update channel is a signed
manifest (Ed25519, public key embedded in the binary) and every downloaded
binary is verified against its SHA-256 before the service restarts with
it. The server only **notifies** updates in the panel; nothing is
installed on the control plane without your confirmation.

Package-managed installs (Chocolatey, Homebrew) run with self-update
disabled: upgrade them with `choco upgrade bdr-agent` or
`brew upgrade bdr-agent`, and the panel's update notifications remain
advisory.

Once the agent is enrolled, start protecting it with
[Your first backup](/bdr/docs/quick-start/first-backup/), and keep agents and
server current following [Upgrades](/bdr/docs/deployment/upgrades/).
