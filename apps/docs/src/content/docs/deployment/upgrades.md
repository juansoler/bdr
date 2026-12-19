---
title: Updates and the release channel
description: How BDR publishes signed releases, notifies the panel and lets you confirm server updates while agents update themselves and verify signatures.
sidebar:
  order: 3
---

BDR releases are published on GitHub together with a cryptographically signed manifest, `latest.json` plus `latest.json.sig`. The control plane reads that manifest, compares it with its own version and **notifies** you in the panel. Nothing on the server is installed without your confirmation — the decision is always human. Agents behave differently: when the control offers them a newer binary they update themselves while idle, verifying what they download.

This page explains the channel, what the panel shows, and how to apply an update for each installation mode: native installer, Docker Compose stack and agents. New installations start from [Binary install](/bdr/docs/quick-start/binary-install/) or [Production deployment](/bdr/docs/deployment/production/).

## The signed release channel

Every release ships the versioned artifacts for each platform — server bundles, agent binaries, installers, the rescue ISO — next to two channel files:

| File | Content |
|---|---|
| `latest.json` | Manifest for the newest release: version, channel, release date, release-notes link and, per platform, the download URL and SHA-256 of each artifact |
| `latest.json.sig` | Detached Ed25519 signature over the exact bytes of `latest.json` |
| `SHA256SUMS` | Checksums of the release assets, for manual verification |

The public key that verifies the channel is **embedded in `bdr-control`** (and in the agents); the private signing key stays offline in the release process, never on the servers or in the repository. The control fetches `https://github.com/juansoler/bdr/releases/latest/download/latest.json` with its `.sig`, refuses a manifest whose signature does not match the embedded key (no valid signature, no result), and only then compares versions. A newer version is recorded in the audit log and announced to the panel; if the signature or the download is wrong, the channel simply reports an error and the last known state stays as it was.

You can inspect the channel by hand at any time:

```bash
# 1 · Checksums: download assets with their real names first
curl -fsSLO https://github.com/juansoler/bdr/releases/latest/download/SHA256SUMS
shasum -a 256 -c SHA256SUMS          # or: sha256sum -c SHA256SUMS

# 2 · Signed update channel (public key embedded, packages/updatekey)
curl -fsSL -O https://github.com/juansoler/bdr/releases/latest/download/latest.json{,.sig}
```

:::tip[Always use `-L` with `curl` against release URLs]
GitHub serves release assets through a redirect to storage; without `-L` you download zero-byte files and every check against them fails for the wrong reason. `shasum -c` resolves the file names exactly as they appear in `SHA256SUMS`, so fetch each asset under its real name before verifying.
:::

## The server notifies, you decide

The control checks the channel at start and periodically afterwards. When a newer release is published, the panel shows an update banner with the text **Update vX.Y.Z available**, the version currently running, a link to the release notes, and an **Update now** button. The wording is deliberate: *notified; nothing installs without your confirmation*. The check itself is audited (`update.available`), so the moment a release was noticed is recorded even if you wait before applying it.

The panel never installs the update by itself, and neither does any background timer. When you press **Update now** the server audits the attempt (`update.install.started`), downloads the server bundle for its platform from the manifest, checks it against the SHA-256 declared in the signed manifest, stages the swap and records the result (`update.install.staged` or `update.install.failed`). A failed download or checksum mismatch leaves the running installation untouched.

## Applying a server update

How you apply an update depends on how the server was installed. Whatever the mode, take a database backup first if the jump is large or includes migrations, and verify the audit chain when you are done.

### Native installation (Linux, macOS, Windows)

On Linux and macOS, **Update now** in the panel does the whole job for a native installation:

1. Downloads the server bundle for the host platform and verifies its SHA-256 against the signed manifest.
2. Extracts the new binaries and replaces the running executable, keeping the previous binary as `.old` for a manual rollback.
3. Re-executes the process in place, so systemd or launchd sees the same service with a new binary inside.

The swap happens last: if anything fails before it, the current binary and services are left exactly as they were. The service user must own the binary directory (the installer uses `/opt/bdr/bin` for this reason), because the update renames files next to the executable.

On Windows the running `.exe` cannot replace itself, so the panel's notification is the trigger for a manual step: apply the release by running the installer from that release (PowerShell as administrator). Re-running the installer keeps the data directory and the existing generated secrets — it only creates them when they are missing.

If you prefer not to use the in-panel update on Linux or macOS, re-running the installer script from the release download is the equivalent manual path, and it also preserves your data and secrets.

After the restart, confirm the version and health, and verify the audit chain:

```bash
curl -k https://bdr.<domain>/healthz
curl -kL https://bdr.<domain>/api/v1/admin/audit/verify -H "Authorization: Bearer $BDR_ADMIN_TOKEN"
```

### Docker Compose stack

In the production Compose stack the server is built from the repository checkout, so updates follow the runbook rather than the in-panel button:

```bash
git pull && docker compose -f docker-compose.prod.yml build
docker compose -f docker-compose.prod.yml stop control
./scripts/backup-control-db.sh            # backup BEFORE starting the new version
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml logs control | grep -i migración
```

The panel is embedded in `control`, so stopping `control` is the step that matters. If you enabled the `server` profile for the Kopia Repository Server, add `--profile server` to the `up` command as shown in [Production deployment](/bdr/docs/deployment/production/). The database migrations are incremental and are applied by `control` when it starts; take the dump before bringing the new version up, and if a release ever needs to be reverted, restore that previous dump as described in [Production deployment](/bdr/docs/deployment/production/).

:::caution[Migrations are one-way unless you have the dump]
The control applies all pending migrations on start. Rolling the containers back to an older image does not undo them, so the `./scripts/backup-control-db.sh` step before `up -d` is what makes a rollback possible. Keep the dump until you have confirmed the new version is healthy.
:::

## Agents update themselves

Agents are updated from the control plane, not by hand. The control compares the agent version with the signed manifest and offers the matching agent binary (with its SHA-256) in the heartbeat response. When the agent is idle it downloads the binary over its mTLS channel, verifies the SHA-256, replaces its own executable atomically — keeping the previous one as `.old` — and restarts: in place on Linux and macOS, through a clean service restart on Windows.

- **Never mid-job.** If a backup or restore is running, the offered update waits for the next idle heartbeat; a forced update is postponed rather than interrupting the job.
- **Forced update from the panel.** Each agent card shows the running and control versions; when they differ the panel offers **Force update**, and the result appears as the **Forced update** row. The agent still applies the offer only when idle, with the same signature/checksum verification.
- **Reinstalling works too.** Running the platform installer/package with the newer release also updates the agent; its configuration and mTLS identity are kept in the data directory.
- **Package-managed agents (`BDR_NO_SELFUPDATE=1`).** Agents installed via [Chocolatey or Homebrew](/bdr/docs/quick-start/package-managers/) disable self-update so the package manager remains the source of truth (`choco upgrade bdr-agent` / `brew upgrade bdr-agent`).

Because the agent verifies the SHA-256 declared in the manifest that the control signed, a tampered or truncated download is rejected and the old binary stays in place. If a new agent build ever misbehaves, the `.old` binary next to it is the manual rollback path.

## What updates where

| Component | How it updates | How you confirm |
|---|---|---|
| Control, native Linux/macOS | **Update now** in the panel banner: bundle verified against the manifest SHA-256, binary swapped with `.old` kept, process re-executed in place | Banner clears, `/healthz` is ok, audit verification is green |
| Control, native Windows | Run the release installer as administrator (the running `.exe` cannot replace itself) | Service running, `/healthz` is ok |
| Control, Docker Compose stack | Rebuild and recreate from the repository checkout, after a database dump | Migration lines in the control log, `/healthz` is ok |
| Agents | Self-update when idle with the SHA-256 check, or **Force update** on the agent card | Agent version matches the control version |
| Agents (Chocolatey / Homebrew) | `choco upgrade bdr-agent` or `brew upgrade bdr-agent` (`BDR_NO_SELFUPDATE=1` skips self-update) | Agent version matches the control version |

## If you need to roll back

Rollback is manual and deliberate, because migrations are not reversed automatically. In the Compose stack, restore the database dump taken before the update and bring back the previous binary or image:

```bash
docker compose -f docker-compose.prod.yml stop control
./scripts/backup-control-db.sh restore ./data/db-backups/bdr-YYYYMMDD-HHMM.dump
# put the previous server binary or image back in place, then:
docker compose -f docker-compose.prod.yml up -d
```

For a native installation, the previous server binary sits next to the current one as `.old`; for an agent, the same applies in its install directory. The channel will keep announcing the newer release afterwards — **Update now** is your decision, so the notification does not force you back onto it.

## Versioning and the channel's rules

BDR uses semantic versions (`X.Y.Z`) and the channel is forward-only:

- `latest.json` always describes the newest published release, and the control only accepts a version strictly newer than the one it runs. It will never offer an older release to a server that is already ahead.
- New releases are numbered upward from the last published tag; a fix over an already published version becomes the next patch, not a re-release of the old tag. That is why you will always see the panel move forward.
- Reverting is an installation action, not a channel action: restore the previous database dump and the previous binary (the `.old` copy or the installer of the older release) if you need to go back.

A build without a usable public key, or with the update channel disabled, simply does not check. If the panel reports a channel error, the running version stays untouched until the channel is reachable again — an unreachable channel is never a reason to install anything.
